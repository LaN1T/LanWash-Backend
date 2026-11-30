package app

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
	"github.com/mixelka75/lanwash-backend/internal/payments"
)

type Payment struct {
	ID     string `json:"id" db:"id"`
	UserID string `json:"-" db:"user_id"`
	App    string `json:"-" db:"app"`
	// Web — платёж начат в веб-приложении (cookie-сессия): после оплаты возвращаемся в браузер, а не в Android.
	Web             bool    `json:"-" db:"web"`
	Kind            string  `json:"kind" db:"kind"`
	OwnerID         string  `json:"ownerId" db:"owner_id"`
	PlanID          *string `json:"planId" db:"plan_id"`
	NetworkName     string  `json:"-" db:"network_name"`
	Amount          int     `json:"amount" db:"amount"`
	Description     string  `json:"description" db:"description"`
	Status          string  `json:"status" db:"status"`
	Provider        string  `json:"provider" db:"provider"`
	ProviderID      *string `json:"-" db:"provider_payment_id"`
	ConfirmationURL string  `json:"confirmationUrl" db:"confirmation_url"`
	// ResultID — id выданного абонемента или подключённой сети после успешной оплаты.
	ResultID  *string `json:"resultId" db:"result_id"`
	CreatedAt int64   `json:"createdAt" db:"created_at"`
	// PlanTerms — условия абонемента на момент начала оплаты (у платежей до версии 1.5 их нет).
	PlanTerms *domain.SubscriptionPlan `json:"-" db:"plan_terms"`
}

const paymentCols = `id, user_id, app, web, kind, owner_id, plan_id, network_name, amount, description, status, provider, provider_payment_id,
	confirmation_url, result_id, created_at, plan_terms`

type PaymentInput struct {
	Kind string `json:"kind"` // subscription | network
	// PlanID — какой абонемент сети купить. Приложения до 1.4 присылают только ownerId: им продаётся первый действующий абонемент.
	PlanID      string `json:"planId"`
	OwnerID     string `json:"ownerId"`
	NetworkName string `json:"networkName"`
}

// errPaymentsOff — оплата не настроена на сервере: нет ключей ЮKassa и тестовый шлюз выключен.
var errPaymentsOff = &domain.Error{Status: 503, Message: "Оплата пока недоступна"}

// StartPayment проверяет условия покупки, создаёт платёж у провайдера и возвращает ссылку на страницу оплаты.
func (s *Service) StartPayment(ctx context.Context, a *Actor, in PaymentInput) (Payment, error) {
	if a == nil {
		return Payment{}, domain.ErrSignIn
	}
	if in.Kind == "network" {
		return Payment{}, &domain.Error{Status: 410, Message: "Разовая оплата сети отключена. Обновите приложение: теперь действует месячный тариф и оплата по счёту"}
	}
	// Без ЮKassa и тестового шлюза оплата не начинается: платёж не создаётся, человек сразу видит причину.
	if s.provider.Name() == (payments.Disabled{}).Name() {
		return Payment{}, errPaymentsOff
	}
	p := Payment{ID: auth.RandomID("payment"), UserID: a.User.ID, App: string(a.App), Web: a.ViaCookie && s.cfg.WebAppURL != "",
		Kind: in.Kind, Status: string(payments.Pending), Provider: s.provider.Name()}
	var existing *Payment
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		switch in.Kind {
		case "subscription":
			if err := requireRole(a, domain.RoleClient); err != nil {
				return err
			}
			var plan *domain.SubscriptionPlan
			var err error
			if in.PlanID != "" {
				plan, err = db.One[domain.SubscriptionPlan](ctx, tx, `select `+planCols+` from subscription_plans where id = $1 and active`, in.PlanID)
			} else {
				plan, err = db.One[domain.SubscriptionPlan](ctx, tx, `select `+planCols+` from subscription_plans where owner_id = $1 and active
					order by created_at, id limit 1`, in.OwnerID)
			}
			if err != nil {
				return err
			}
			if plan == nil {
				return domain.Invalid("Абонемент в этой сети пока не продаётся")
			}
			var washName string
			err = tx.QueryRow(ctx, `select name from washes where owner_id = $1 and published order by created_at limit 1`, plan.OwnerID).Scan(&washName)
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.NotFound("Сеть моек не найдена")
			}
			if err != nil {
				return err
			}
			title := washName
			var network string
			if tx.QueryRow(ctx, `select name from networks where owner_id = $1 and active`, plan.OwnerID).Scan(&network) == nil {
				title = network
			}
			p.OwnerID, p.PlanID, p.Amount, p.PlanTerms = plan.OwnerID, &plan.ID, plan.Price, plan
			p.Description = "Абонемент «" + plan.Title + "» · " + title
		case "network":
			if err := requireRole(a, domain.RoleOwner); err != nil {
				return err
			}
			name := domain.Trim(in.NetworkName)
			if domain.Len(name) < 2 || domain.Len(name) > 60 {
				return domain.Invalid("Введите название сети от 2 до 60 символов")
			}
			p.OwnerID, p.NetworkName = a.User.Owner(), name
			if err := db.Lock(ctx, tx, ownerKey(p.OwnerID)); err != nil {
				return err
			}
			// Начатая оплата сети продолжается, а не создаётся вторая: иначе две оплаты подряд спишут деньги дважды.
			started, err := db.One[Payment](ctx, tx, `select `+paymentCols+` from payments where owner_id = $1 and kind = 'network'
				and status = 'pending' and confirmation_url <> '' and created_at > $2 order by created_at desc limit 1`,
				p.OwnerID, now-s.cfg.PaymentWindow.Milliseconds())
			if err != nil {
				return err
			}
			if started != nil {
				existing = started
				return nil
			}
			count, active, err := networkState(ctx, tx, p.OwnerID)
			if err != nil {
				return err
			}
			if active {
				return domain.Invalid("Сеть уже активна")
			}
			if count < 2 {
				return domain.Invalid("Для сети нужны хотя бы две мойки")
			}
			p.Amount = domain.NetworkPrice(count)
			p.Description = "Подключение сети «" + name + "»"
		default:
			return domain.Invalid("Неизвестный тип платежа")
		}
		p.CreatedAt = now
		_, err := tx.Exec(ctx, `insert into payments (id, user_id, app, web, kind, owner_id, plan_id, network_name, amount, description, status,
			provider, created_at, updated_at, plan_terms) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'pending', $11, $12, $12, $13)`,
			p.ID, p.UserID, p.App, p.Web, p.Kind, p.OwnerID, p.PlanID, p.NetworkName, p.Amount, p.Description, p.Provider, now, p.PlanTerms)
		return err
	})
	if err != nil {
		return Payment{}, err
	}
	if existing != nil {
		return *existing, nil
	}
	created, err := s.provider.Create(ctx, payments.CreateRequest{PaymentID: p.ID, Amount: p.Amount, Description: p.Description,
		ReturnURL: s.returnURL(p), CustomerPhone: a.User.Phone})
	if err != nil {
		s.log.Error("payment create", "payment", p.ID, "provider", p.Provider, "err", err)
		_, _ = s.pool.Exec(ctx, `update payments set status = 'canceled', updated_at = $2 where id = $1`, p.ID, s.Now())
		return Payment{}, &domain.Error{Status: 502, Message: "Не удалось создать платёж. Попробуйте позже"}
	}
	p.ConfirmationURL = created.ConfirmationURL
	if _, err := s.pool.Exec(ctx, `update payments set provider_payment_id = $2, confirmation_url = $3, updated_at = $4 where id = $1`,
		p.ID, created.ProviderID, created.ConfirmationURL, s.Now()); err != nil {
		return Payment{}, err
	}
	return p, nil
}

func networkState(ctx context.Context, q db.Q, ownerID string) (published int, active bool, err error) {
	err = q.QueryRow(ctx, `select (select count(*)::int from washes where owner_id = $1 and published),
		exists(select 1 from networks where owner_id = $1 and active)`, ownerID).Scan(&published, &active)
	return
}

func (s *Service) getPayment(ctx context.Context, id string) (*Payment, error) {
	p, err := db.One[Payment](ctx, s.pool, `select `+paymentCols+` from payments where id = $1`, id)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, domain.NotFound("Платёж не найден")
	}
	return p, nil
}

// PaymentStatus — статус для приложения. Если вебхук ещё не пришёл, спрашиваем провайдера сами.
func (s *Service) PaymentStatus(ctx context.Context, a *Actor, id string) (Payment, error) {
	p, err := s.getPayment(ctx, id)
	if err != nil {
		return Payment{}, err
	}
	if a == nil || p.UserID != a.User.ID {
		return Payment{}, domain.NotFound("Платёж не найден")
	}
	if p.Status == string(payments.Pending) && p.Provider != "test" && p.ProviderID != nil {
		if status, err := s.providerStatus(ctx, p); err == nil && status != payments.Pending {
			if err := s.ApplyPayment(ctx, p.ID, status); err != nil {
				return Payment{}, err
			}
			return s.PaymentStatus(ctx, a, id)
		}
	}
	return *p, nil
}

// ApplyPayment фиксирует итог платежа. Выдача абонемента или подключение сети — в той же транзакции; повторный вызов ничего не меняет.
func (s *Service) ApplyPayment(ctx context.Context, id string, status payments.Status) error {
	if status != payments.Succeeded && status != payments.Canceled {
		return nil
	}
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		p, err := db.One[Payment](ctx, tx, `select `+paymentCols+` from payments where id = $1 for update`, id)
		if err != nil {
			return err
		}
		if p == nil {
			return domain.NotFound("Платёж не найден")
		}
		if p.Status != string(payments.Pending) && !(p.Status == string(payments.Canceled) && status == payments.Succeeded) {
			return nil
		}
		var resultID *string
		if status == payments.Succeeded {
			if err := db.Lock(ctx, tx, ownerKey(p.OwnerID)); err != nil {
				return err
			}
			switch p.Kind {
			case "subscription":
				// Условия — те, за которые клиент заплатил: абонемент мог измениться или уйти с продажи, пока шла оплата.
				plan := domain.SubscriptionPlan{Title: "10 базовых моек", Visits: 10, ValidityDays: 30, MaxVisitTotal: 800}
				if p.PlanTerms != nil {
					plan = *p.PlanTerms
				} else if p.PlanID != nil { // платёж начат до версии 1.5, условия не сохранены
					found, err := db.One[domain.SubscriptionPlan](ctx, tx, `select `+planCols+` from subscription_plans where id = $1`, *p.PlanID)
					if err != nil {
						return err
					}
					if found != nil {
						plan = *found
					}
				}
				subID := auth.RandomID("subscription")
				if _, err := tx.Exec(ctx, `insert into subscriptions (id, user_id, owner_id, title, remaining_visits, expires_at, created_at, payment_id,
					plan_id, total_visits, max_visit_total) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $5, $10)`, subID, p.UserID, p.OwnerID,
					plan.Title, plan.Visits, now+int64(plan.ValidityDays)*domain.DayMillis, now, p.ID, p.PlanID, plan.MaxVisitTotal); err != nil {
					return err
				}
				resultID = &subID
			case "network":
				count, active, err := networkState(ctx, tx, p.OwnerID)
				if err != nil {
					return err
				}
				if active {
					// Деньги получены, но сеть уже активна (две оплаты подряд). Возврат — вручную в кабинете ЮKassa.
					s.log.Warn("payment for already active network, refund manually", "payment", p.ID, "owner", p.OwnerID)
					break
				}
				netID := auth.RandomID("network")
				if _, err := tx.Exec(ctx, `insert into networks (id, owner_id, name, price, wash_count, created_at, active, payment_id)
					values ($1, $2, $3, $4, $5, $6, true, $7)`, netID, p.OwnerID, p.NetworkName, p.Amount, count, now, p.ID); err != nil {
					return err
				}
				resultID = &netID
			}
		}
		_, err = tx.Exec(ctx, `update payments set status = $2, result_id = $3, updated_at = $4 where id = $1`, id, string(status), resultID, now)
		return err
	})
}

// HandleYooKassaNotification — вебхук ЮKassa. Статус берём из API, а не из тела уведомления.
func (s *Service) HandleYooKassaNotification(ctx context.Context, n payments.Notification) error {
	if s.provider.Name() != "yookassa" || n.Object.ID == "" {
		return nil
	}
	p, err := db.One[Payment](ctx, s.pool, `select `+paymentCols+` from payments where provider = 'yookassa' and provider_payment_id = $1`, n.Object.ID)
	if err != nil || p == nil {
		return err
	}
	status, err := s.providerStatus(ctx, p)
	if err != nil {
		return err
	}
	return s.ApplyPayment(ctx, p.ID, status)
}

// providerStatus спрашивает статус у провайдера и сверяет оплату с платежом в базе: сумма, рубли и наш id в metadata.
// Несовпадение — не оплата этого платежа: статус остаётся «ожидает», в журнал пишется ошибка для разбора вручную.
func (s *Service) providerStatus(ctx context.Context, p *Payment) (payments.Status, error) {
	res, err := s.provider.Status(ctx, *p.ProviderID)
	if err != nil {
		return "", err
	}
	if res.Status == payments.Succeeded &&
		(res.Amount != payments.Amount(p.Amount) || res.Currency != "RUB" || (res.PaymentID != "" && res.PaymentID != p.ID)) {
		s.log.Error("payment does not match provider data", "payment", p.ID, "amount", res.Amount, "currency", res.Currency)
		return payments.Pending, nil
	}
	return res.Status, nil
}

// TestGatewayPayment — данные для страницы тестового шлюза.
func (s *Service) TestGatewayPayment(ctx context.Context, id string) (*Payment, error) {
	if s.provider.Name() != "test" {
		return nil, domain.NotFound("Платёж не найден")
	}
	p, err := s.getPayment(ctx, id)
	// Платёж, созданный у настоящего провайдера, тестовой страницей не оплачивается, даже если сервер переключили в тестовый режим.
	if err == nil && p.Provider != "test" {
		return nil, domain.NotFound("Платёж не найден")
	}
	return p, err
}

// ReturnScheme — куда страница возврата отправляет пользователя после оплаты.
// returnURL — куда провайдер возвращает после оплаты: в веб-приложение сразу на его страницу платежа,
// для Android — на страницу сервера со ссылкой в приложение.
func (s *Service) returnURL(p Payment) string {
	if p.Web {
		return s.cfg.WebAppURL + "/payments/" + url.PathEscape(p.ID)
	}
	return strings.TrimRight(s.cfg.PublicURL, "/") + "/pay/return/" + url.PathEscape(p.ID)
}

// WebReturnOrigin — origin веб-приложения, куда вернётся оплата из браузера (для CSP страницы оплаты); пусто для Android.
func (s *Service) WebReturnOrigin(p Payment) string {
	if !p.Web {
		return ""
	}
	u, err := url.Parse(s.cfg.WebAppURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// ReturnTarget — куда вернуть после оплаты: адрес веб-приложения (web = true) или ссылка Android-приложения.
func (s *Service) ReturnTarget(ctx context.Context, id string) (target string, web bool, err error) {
	p, err := s.getPayment(ctx, id)
	if err != nil {
		return "", false, err
	}
	if p.Web {
		return s.returnURL(*p), true, nil
	}
	if p.App == string(AppBusiness) {
		return "ru.lanwash.business://payment/" + p.ID, false, nil
	}
	return "ru.lanwash.app://payment/" + p.ID, false, nil
}

// pollPendingPayments подстраховывает потерянные вебхуки: раз в тик спрашивает провайдера о свежих платежах.
func (s *Service) pollPendingPayments(ctx context.Context, now int64) {
	if s.provider.Name() == "test" {
		// Тестовый шлюз статус не присылает: брошенные тестовые оплаты закрываются по истечении окна оплаты.
		if _, err := s.pool.Exec(ctx, `update payments set status = 'canceled', updated_at = $1 where status = 'pending'
			and provider = 'test' and created_at <= $2`, now, now-s.cfg.PaymentWindow.Milliseconds()); err != nil {
			s.log.Warn("expire test payments", "err", err)
		}
		return
	}
	rows, err := db.All[Payment](ctx, s.pool, `select `+paymentCols+` from payments where status = 'pending'
		and provider_payment_id is not null and created_at > $1 order by created_at limit 20`, now-s.cfg.PaymentWindow.Milliseconds())
	if err != nil {
		s.log.Warn("poll payments", "err", err)
		return
	}
	for _, p := range rows {
		status, err := s.providerStatus(ctx, &p)
		if err != nil {
			s.log.Warn("payment status", "payment", p.ID, "err", err)
			continue
		}
		if err := s.ApplyPayment(ctx, p.ID, status); err != nil {
			s.log.Error("apply payment", "payment", p.ID, "err", err)
		}
	}
	// Платежи старше окна ожидания закрываем: ЮKassa сама отменяет неоплаченные.
	_, _ = s.pool.Exec(ctx, `update payments set status = 'canceled', updated_at = $1 where status = 'pending' and created_at < $2`,
		now, now-s.cfg.PaymentWindow.Milliseconds()-domain.DayMillis)
}
