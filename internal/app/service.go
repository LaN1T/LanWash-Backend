// Package app — бизнес-логика LanWash на сервере. Правила перенесены из LocalLanWashRepository.kt:
// те же проверки и те же тексты ошибок, но проверяет их сервер, а не телефон.
package app

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
	"github.com/mixelka75/lanwash-backend/internal/media"
	"github.com/mixelka75/lanwash-backend/internal/payments"
)

type App string

const (
	AppClient   App = "client"
	AppBusiness App = "business"
)

// Allows — какие роли входят в каждое приложение.
func (a App) Allows(role domain.Role) bool {
	switch a {
	case AppClient:
		return role == domain.RoleClient
	case AppBusiness:
		return role == domain.RoleOwner || role == domain.RoleEmployee || role == domain.RoleAdmin
	}
	return false
}

func (a App) Valid() bool { return a == AppClient || a == AppBusiness }

// Actor — пользователь запроса.
type Actor struct {
	User        domain.User
	App         App
	SessionHash []byte
	// ViaCookie — сессия пришла из cookie веб-приложения: изменяющие запросы требуют X-CSRF-Token.
	ViaCookie bool
}

// MaxSessionAge — предел жизни сессии с момента входа, даже если ей постоянно пользуются (скользящий срок — SessionTTL).
const MaxSessionAge = 365 * 24 * time.Hour

type Config struct {
	PublicURL string // https://api.example.ru — для ссылок на оплату и возврат
	// WebAppURL — адрес веб-приложения (https://app.lanwash.ru): туда возвращается браузер после оплаты из веба.
	WebAppURL     string
	SessionTTL    time.Duration
	PaymentWindow time.Duration // сколько ждать оплату, прежде чем перестать опрашивать провайдера
	// LegacyClientQR — принимать постоянный QR lanwash:client:<id> из приложений 1.4 (GET /v1/clients/{id}, визит по clientId).
	// Выключить, когда клиенты и кассиры обновятся на версию с суточным QR.
	LegacyClientQR bool
}

type Service struct {
	pool     *pgxpool.Pool
	box      *auth.Box
	media    *media.Store
	provider payments.Provider
	cfg      Config
	log      *slog.Logger
	// Now — текущее время в миллисекундах; подменяется в тестах.
	Now func() int64
	// lastSweep — когда последний раз искали файлы без записи в базе (раз в сутки).
	lastSweep atomic.Int64
	// lastMaintain — время последнего успешного обслуживания (для метрик и проверки, что тикер жив).
	lastMaintain atomic.Int64
}

func New(pool *pgxpool.Pool, box *auth.Box, store *media.Store, provider payments.Provider, cfg Config, log *slog.Logger) *Service {
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = 90 * 24 * time.Hour
	}
	if cfg.PaymentWindow == 0 {
		cfg.PaymentWindow = 2 * time.Hour
	}
	return &Service{pool: pool, box: box, media: store, provider: provider, cfg: cfg, log: log,
		Now: func() int64 { return time.Now().UnixMilli() }}
}

func (s *Service) Provider() payments.Provider { return s.provider }

// CSRFToken — токен для cookie-сессии; привязан к сессии и не хранится.
func (s *Service) CSRFToken(sessionHash []byte) string { return s.box.CSRFToken(sessionHash) }

func (s *Service) CheckCSRF(a *Actor, token string) bool {
	return s.box.CheckCSRF(a.SessionHash, token)
}

// SecureCookies — cookie с флагом Secure, если сервер работает по HTTPS.
func (s *Service) SecureCookies() bool { return strings.HasPrefix(s.cfg.PublicURL, "https://") }

// write выполняет мутацию в одной транзакции. Полное обслуживание данных делает тикер раз в 30 секунд;
// мутации, которым важны сгоревшие бонусы и неявки, обслуживают только свои данные (expireLots, cancelStale).
func (s *Service) write(ctx context.Context, fn func(tx pgx.Tx, now int64) error) error {
	now := s.Now()
	return db.Tx(ctx, s.pool, func(tx pgx.Tx) error { return fn(tx, now) })
}

// Колонки для сканирования в доменные структуры.
const (
	userCols = `id, name, phone, role, owner_id, wash_id, tax_id, guest`
	washCols = `w.id, w.owner_id, w.name, w.address, w.latitude, w.longitude, w.posts,
		coalesce((select round(avg(r.rating)::numeric, 1)::float8 from reviews r where r.wash_id = w.id), 0) as rating,
		(select count(*)::int from reviews r where r.wash_id = w.id) as review_count,
		w.hours, w.contact_phone, w.published, w.open,
		case when w.logo_media is null then null else 'media:' || w.logo_media end as logo_path,
		w.description,
		case when w.cover_media is null then null else 'media:' || w.cover_media end as cover_path`
	serviceCols     = `id, wash_id, name, description, price, duration_minutes, extra, enabled`
	carCols         = `id, user_id, brand, model, plate, region, is_default`
	appointmentCols = `a.id, a.user_id, a.wash_id, a.car_id, a.service_ids, a.start_at, a.duration_minutes, a.total,
		a.bonus_spend, a.cashback, a.status, a.post, a.completed_at, a.service_quotes, a.car_title, a.car_plate,
		a.car_region, a.subscription_id, a.loyalty_rules_quote, a.arrived_at, a.cancel_reason, a.walk_in`
	lotCols       = `id, user_id, owner_id, amount, remaining, expires_at, created_at`
	operationCols = `id, user_id, owner_id, type, amount, created_at, description, source_id, wash_id, actor_user_id, payment_channel`
	// subscription_price для приложений до 1.4 — цена первого действующего абонемента сети.
	rulesCols = `owner_id, cashback_percent, max_spend_percent, validity_days,
		coalesce((select p.price from subscription_plans p where p.owner_id = loyalty_rules.owner_id and p.active
			order by p.created_at, p.id limit 1), 0) as subscription_price`
	employeeCols     = `id, owner_id, wash_id, name, position, active, phone, id as user_id`
	subscriptionCols = `id, user_id, owner_id, title, remaining_visits, expires_at, plan_id, total_visits, max_visit_total`
	availabilityCols = `employee_id, day, status, start_minute, end_minute, note, updated_at, updated_by`
	planCols         = `id, owner_id, title, visits, price, validity_days, max_visit_total, active, created_at`
	networkCols      = `id, owner_id, name, price, wash_count, created_at, active, valid_until, billing_period`
	invoiceCols      = `id, network_id, owner_id, period, amount, wash_count, status, created_at, paid_at`
	receiptCols      = `id, user_id, wash_id, amount, created_at, approved,
		case when photo_media is null then null else 'media:' || photo_media end as photo_path, approved_at, cashback`
	applicationCols = `id, contact_name, phone, contact_phone, wash_name, address, posts, services,
		case when logo_media is null then null else 'media:' || logo_media end as logo_path,
		array(select 'media:' || p from unnest(photo_media) p) as photo_paths,
		status, rejection_reason, created_at, latitude, longitude, wash_id, existing_owner_id, temporary_password,
		description, case when cover_media is null then null else 'media:' || cover_media end as cover_path,
		credentials_expires_at, claim_hash is not null as has_claim`
	complaintCols = `id, wash_id, title, description, created_at, resolved`
)

func requireRole(a *Actor, role domain.Role) error {
	if a == nil {
		return domain.ErrSignIn
	}
	if a.User.Role != role {
		return domain.ErrWrongRole
	}
	return nil
}

func getWash(ctx context.Context, q db.Q, id string) (*domain.Wash, error) {
	w, err := db.One[domain.Wash](ctx, q, `select `+washCols+` from washes w where w.id = $1`, id)
	if err != nil {
		return nil, err
	}
	if w == nil {
		return nil, domain.NotFound("Мойка не найдена")
	}
	return w, nil
}

// mayManageWash: владелец — своей сетью, сотрудник — только своей мойкой и пока активен.
func mayManageWash(ctx context.Context, q db.Q, a *Actor, washID string) (bool, error) {
	switch a.User.Role {
	case domain.RoleOwner:
		var ok bool
		err := q.QueryRow(ctx, `select exists(select 1 from washes where id = $1 and owner_id = $2)`, washID, a.User.Owner()).Scan(&ok)
		return ok, err
	case domain.RoleEmployee:
		if a.User.WashID == nil || *a.User.WashID != washID {
			return false, nil
		}
		var ok bool
		err := q.QueryRow(ctx, `select exists(select 1 from employees where id = $1 and active)`, a.User.ID).Scan(&ok)
		return ok, err
	}
	return false, nil
}

func requireManage(ctx context.Context, q db.Q, a *Actor, washID string) error {
	ok, err := mayManageWash(ctx, q, a, washID)
	if err != nil {
		return err
	}
	if !ok {
		return domain.Forbidden("Нет доступа к этой мойке")
	}
	return nil
}

func requireCashier(ctx context.Context, q db.Q, a *Actor, washID string) error {
	if err := requireRole(a, domain.RoleEmployee); err != nil {
		return err
	}
	ok, err := mayManageWash(ctx, q, a, washID)
	if err != nil {
		return err
	}
	if !ok {
		return domain.Forbidden("Подтверждать оплату и чеки может только сотрудник этой мойки")
	}
	return nil
}

func rulesFor(ctx context.Context, q db.Q, ownerID string) (domain.LoyaltyRules, error) {
	r, err := db.One[domain.LoyaltyRules](ctx, q, `select `+rulesCols+` from loyalty_rules where owner_id = $1`, ownerID)
	if err != nil {
		return domain.LoyaltyRules{}, err
	}
	if r == nil {
		return domain.DefaultRules(ownerID), nil
	}
	return *r, nil
}

func ownerKey(ownerID string) string { return "owner:" + ownerID }
func userKey(userID string) string   { return "user:" + userID }
func phoneKey(phone string) string   { return "phone:" + phone }

// expireLots сжигает бонусы с истёкшим сроком. Пустые userID/ownerID — по всему сервису (тикер),
// иначе только счёт клиента в сети — перед расчётом баланса в мутации.
func expireLots(ctx context.Context, q db.Q, now int64, userID, ownerID string) error {
	_, err := q.Exec(ctx, `
		with old as (
			select id, remaining from bonus_lots where remaining > 0 and expires_at <= $1
				and ($2 = '' or user_id = $2) and ($3 = '' or owner_id = $3) for update
		), upd as (
			update bonus_lots b set remaining = 0 from old where b.id = old.id
			returning b.id, b.user_id, b.owner_id, old.remaining
		)
		insert into wallet_operations (id, user_id, owner_id, type, amount, created_at, description, source_id, payment_channel)
		select 'expire:' || id, user_id, owner_id, 'EXPIRED', remaining, $1, 'Истёк срок действия бонусов', id, 'SYSTEM' from upd
		on conflict (id) do nothing`, now, userID, ownerID)
	return err
}

// cancelStale отменяет ожидающие записи прошедших дней (EXPIRED) и неявки — без заезда в бокс через 20 минут после начала (NO_SHOW).
// Резерв бонусов и абонемента освобождается вместе с записью. Пустые userID/washID — по всему сервису.
func cancelStale(ctx context.Context, q db.Q, now int64, userID, washID string) error {
	_, err := q.Exec(ctx, `update appointments set status = 'CANCELLED',
			cancel_reason = case when start_at < $1 then 'EXPIRED' else 'NO_SHOW' end
		where status = 'EXPECTED' and (start_at < $1 or arrived_at is null and start_at <= $2)
			and ($3 = '' or user_id = $3) and ($4 = '' or wash_id = $4)`,
		domain.StartOfDay(now), now-int64(domain.NoShowMinutes)*60_000, userID, washID)
	return err
}

// maintain — порт SnapshotMaintenance.refresh для тикера: сгорание бонусов, неявки и записи прошедших дней по всему сервису,
// а также невыданные временные пароли с истёкшим сроком.
func maintain(ctx context.Context, q db.Q, now int64) error {
	if err := expireLots(ctx, q, now, "", ""); err != nil {
		return err
	}
	if err := cancelStale(ctx, q, now, "", ""); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `update wash_applications set temporary_password = ''
		where temporary_password <> '' and credentials_expires_at <= $1`, now)
	return err
}

// Maintain запускается фоновым тикером.
func (s *Service) Maintain(ctx context.Context) error {
	now := s.Now()
	if err := db.Tx(ctx, s.pool, func(tx pgx.Tx) error { return maintain(ctx, tx, now) }); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `delete from sessions where expires_at <= $1 or created_at <= $2`, now, now-MaxSessionAge.Milliseconds()); err != nil {
		return err
	}
	s.cleanupMedia(ctx, now)
	if last := s.lastSweep.Load(); now-last >= domain.DayMillis {
		s.lastSweep.Store(now)
		s.sweepMediaFiles(ctx, now)
	}
	s.pollPendingPayments(ctx, now)
	s.lastMaintain.Store(now)
	return nil
}

func strPtr(s string) *string { return &s }

// Health — база отвечает за 2 секунды.
func (s *Service) Health(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return s.pool.Ping(ctx)
}

// Stats — значения для /metrics: пул базы, место на диске с фото, время последнего успешного обслуживания.
func (s *Service) Stats() map[string]float64 {
	st := s.pool.Stat()
	free, share, _ := s.media.Free()
	return map[string]float64{
		"db_conns_total": float64(st.TotalConns()), "db_conns_acquired": float64(st.AcquiredConns()),
		"db_conns_max": float64(st.MaxConns()), "db_acquire_wait_total": float64(st.EmptyAcquireCount()),
		"media_free_bytes": float64(free), "media_free_share": share,
		"maintenance_last_success_seconds": float64(s.lastMaintain.Load()) / 1000,
	}
}
