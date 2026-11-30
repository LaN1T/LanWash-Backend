package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

type WashProfileInput struct {
	Description  string  `json:"description"`
	Hours        string  `json:"hours"`
	CoverMediaID *string `json:"coverMediaId"`
	LogoMediaID  *string `json:"logoMediaId"`
}

func (s *Service) UpdateWashProfile(ctx context.Context, a *Actor, washID string, in WashProfileInput) error {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return err
	}
	description, hours := domain.Trim(in.Description), domain.Trim(in.Hours)
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		if _, err := getWash(ctx, tx, washID); err != nil {
			return err
		}
		if err := requireManage(ctx, tx, a, washID); err != nil {
			return err
		}
		if domain.Len(description) > 500 {
			return domain.Invalid("Описание должно содержать до 500 символов")
		}
		if !domain.IsValidWashHours(hours) {
			return domain.Invalid("Введите время работы в формате ЧЧ:ММ–ЧЧ:ММ или «Круглосуточно»")
		}
		for id, kind := range map[*string]string{in.CoverMediaID: "cover", in.LogoMediaID: "logo"} {
			if id != nil {
				if err := attachMedia(ctx, tx, a, *id, kind); err != nil {
					return err
				}
			}
		}
		_, err := tx.Exec(ctx, `update washes set description = $2, hours = $3, cover_media = coalesce($4, cover_media),
			logo_media = coalesce($5, logo_media) where id = $1`, washID, description, hours, in.CoverMediaID, in.LogoMediaID)
		return err
	})
}

func (s *Service) RemoveWashCover(ctx context.Context, a *Actor, washID string) error {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return err
	}
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		if _, err := getWash(ctx, tx, washID); err != nil {
			return err
		}
		if err := requireManage(ctx, tx, a, washID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update washes set cover_media = null where id = $1`, washID)
		return err
	})
}

type ServiceInput struct {
	Name            string `json:"name"`
	Description     string `json:"description"`
	Price           int    `json:"price"`
	DurationMinutes int    `json:"durationMinutes"`
	Extra           bool   `json:"extra"`
	Enabled         *bool  `json:"enabled"`
}

func (in ServiceInput) validate() error {
	if err := validateServiceInfo(in.Name, in.Price, in.DurationMinutes, false); err != nil {
		return err
	}
	if domain.Len(domain.Trim(in.Description)) > 200 {
		return domain.Invalid("Описание должно содержать до 200 символов")
	}
	return nil
}

func (s *Service) AddService(ctx context.Context, a *Actor, washID string, in ServiceInput) (domain.Service, error) {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return domain.Service{}, err
	}
	svc := domain.Service{ID: washID + "-s" + strings.TrimPrefix(auth.RandomID("x"), "x-"), WashID: washID, Name: domain.Trim(in.Name),
		Description: domain.Trim(in.Description), Price: in.Price, DurationMinutes: in.DurationMinutes, Extra: in.Extra, Enabled: true}
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		if _, err := getWash(ctx, tx, washID); err != nil {
			return err
		}
		if err := requireManage(ctx, tx, a, washID); err != nil {
			return err
		}
		if err := in.validate(); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into services (id, wash_id, name, description, price, duration_minutes, extra, position)
			values ($1, $2, $3, $4, $5, $6, $7, (select coalesce(max(position), -1) + 1 from services where wash_id = $2))`,
			svc.ID, washID, svc.Name, svc.Description, svc.Price, svc.DurationMinutes, svc.Extra)
		return err
	})
	return svc, err
}

func (s *Service) UpdateService(ctx context.Context, a *Actor, id string, in ServiceInput) error {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return err
	}
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		var washID string
		if err := tx.QueryRow(ctx, `select wash_id from services where id = $1`, id).Scan(&washID); err != nil {
			if err == pgx.ErrNoRows {
				return domain.NotFound("Услуга не найдена")
			}
			return err
		}
		if err := requireManage(ctx, tx, a, washID); err != nil {
			return err
		}
		if err := in.validate(); err != nil {
			return err
		}
		enabled := in.Enabled == nil || *in.Enabled
		_, err := tx.Exec(ctx, `update services set name = $2, description = $3, price = $4, duration_minutes = $5, extra = $6, enabled = $7
			where id = $1`, id, domain.Trim(in.Name), domain.Trim(in.Description), in.Price, in.DurationMinutes, in.Extra, enabled)
		return err
	})
}

// UpdateLoyaltyRules сохраняет кешбэк, лимит списания и срок бонусов.
// legacyPrice присылают приложения до 1.4: так они меняют цену первого абонемента сети (0 снимает его с продажи).
func (s *Service) UpdateLoyaltyRules(ctx context.Context, a *Actor, in domain.LoyaltyRules, legacyPrice *int) error {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return err
	}
	in.OwnerID = a.User.Owner()
	in.SubscriptionPrice = 0
	if legacyPrice != nil {
		in.SubscriptionPrice = *legacyPrice
	}
	if err := domain.ValidateRules(in); err != nil {
		return err
	}
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := db.Lock(ctx, tx, ownerKey(in.OwnerID)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into loyalty_rules (owner_id, cashback_percent, max_spend_percent, validity_days) values ($1, $2, $3, $4)
			on conflict (owner_id) do update set cashback_percent = $2, max_spend_percent = $3, validity_days = $4`,
			in.OwnerID, in.CashbackPercent, in.MaxSpendPercent, in.ValidityDays); err != nil {
			return err
		}
		if legacyPrice == nil {
			return nil
		}
		var planID string
		err := tx.QueryRow(ctx, `select id from subscription_plans where owner_id = $1 and active order by created_at, id limit 1`, in.OwnerID).Scan(&planID)
		switch {
		case err == nil && *legacyPrice == 0:
			_, err = tx.Exec(ctx, `update subscription_plans set active = false where id = $1`, planID)
		case err == nil:
			_, err = tx.Exec(ctx, `update subscription_plans set price = $2 where id = $1`, planID, *legacyPrice)
		case errors.Is(err, pgx.ErrNoRows) && *legacyPrice > 0:
			_, err = tx.Exec(ctx, `insert into subscription_plans (id, owner_id, title, visits, price, validity_days, max_visit_total, created_at)
				values ($1, $2, '10 базовых моек', 10, $3, 30, 800, $4)`, auth.RandomID("plan"), in.OwnerID, *legacyPrice, now)
		case errors.Is(err, pgx.ErrNoRows):
			err = nil
		}
		return err
	})
}

type PlanInput struct {
	Title         string `json:"title"`
	Visits        int    `json:"visits"`
	Price         int    `json:"price"`
	ValidityDays  int    `json:"validityDays"`
	MaxVisitTotal int    `json:"maxVisitTotal"`
	Active        *bool  `json:"active"`
}

// SavePlan создаёт абонемент сети (id пустой) или меняет его. Уже купленные абонементы сохраняют свои условия.
func (s *Service) SavePlan(ctx context.Context, a *Actor, id string, in PlanInput) (domain.SubscriptionPlan, error) {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return domain.SubscriptionPlan{}, err
	}
	plan := domain.SubscriptionPlan{ID: id, OwnerID: a.User.Owner(), Title: domain.Trim(in.Title), Visits: in.Visits, Price: in.Price,
		ValidityDays: in.ValidityDays, MaxVisitTotal: in.MaxVisitTotal, Active: in.Active == nil || *in.Active}
	if err := domain.ValidatePlan(plan); err != nil {
		return domain.SubscriptionPlan{}, err
	}
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := db.Lock(ctx, tx, ownerKey(plan.OwnerID)); err != nil {
			return err
		}
		// Правила нужны клиентскому снимку: по ним приложение показывает абонементы сети.
		if _, err := tx.Exec(ctx, `insert into loyalty_rules (owner_id, cashback_percent, max_spend_percent, validity_days)
			values ($1, $2, $3, $4) on conflict (owner_id) do nothing`, plan.OwnerID, 10, 30, 90); err != nil {
			return err
		}
		if id == "" {
			var count int
			if err := tx.QueryRow(ctx, `select count(*)::int from subscription_plans where owner_id = $1 and active`, plan.OwnerID).Scan(&count); err != nil {
				return err
			}
			if count >= 10 {
				return domain.Invalid("В сети может быть до 10 действующих абонементов")
			}
			plan.ID, plan.CreatedAt = auth.RandomID("plan"), now
			_, err := tx.Exec(ctx, `insert into subscription_plans (`+planCols+`) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
				plan.ID, plan.OwnerID, plan.Title, plan.Visits, plan.Price, plan.ValidityDays, plan.MaxVisitTotal, plan.Active, plan.CreatedAt)
			return err
		}
		if err := tx.QueryRow(ctx, `update subscription_plans set title = $3, visits = $4, price = $5, validity_days = $6,
			max_visit_total = $7, active = $8 where id = $1 and owner_id = $2 returning created_at`, id, plan.OwnerID, plan.Title, plan.Visits,
			plan.Price, plan.ValidityDays, plan.MaxVisitTotal, plan.Active).Scan(&plan.CreatedAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.NotFound("Абонемент не найден")
			}
			return err
		}
		return nil
	})
	return plan, err
}

type EmployeeInput struct {
	Name     string `json:"name"`
	Position string `json:"position"`
	Phone    string `json:"phone"`
	// TemporaryPassword присылают приложения до 1.4; без него сервер придумывает пароль сам, как владельцу при одобрении заявки.
	TemporaryPassword string `json:"temporaryPassword"`
}

func (s *Service) AddEmployee(ctx context.Context, a *Actor, washID string, in EmployeeInput) (domain.Employee, error) {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return domain.Employee{}, err
	}
	var employee domain.Employee
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := requireManage(ctx, tx, a, washID); err != nil {
			return err
		}
		name, position := domain.Trim(in.Name), domain.Trim(in.Position)
		if domain.Len(name) < 2 || domain.Len(name) > 60 || position == "" || domain.Len(position) > 60 {
			return domain.Invalid("Введите имя и должность")
		}
		phone := ""
		if domain.Trim(in.Phone) != "" {
			phone = domain.NormalizePhone(in.Phone)
		} else {
			// Без телефона сотрудник получает служебный номер +7900XXXXXXX для входа.
			for range 10 {
				n, err := rand.Int(rand.Reader, big.NewInt(9_000_000))
				if err != nil {
					return err
				}
				candidate := fmt.Sprintf("+7900%d", 1_000_000+n.Int64())
				var taken bool
				if err := tx.QueryRow(ctx, `select exists(select 1 from users where phone = $1)`, candidate).Scan(&taken); err != nil {
					return err
				}
				if !taken {
					phone = candidate
					break
				}
			}
		}
		if err := db.Lock(ctx, tx, phoneKey(phone)); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from users where phone = $1)`, phone).Scan(&taken); err != nil {
			return err
		}
		if !domain.IsValidPhone(phone) || taken {
			return domain.Invalid("Телефон неверен или уже используется")
		}
		temporary := in.TemporaryPassword
		if temporary == "" {
			temporary = auth.TemporaryPassword()
		} else if !domain.IsValidPassword(temporary) {
			return domain.Invalid("Временный пароль слишком простой")
		}
		hash, err := auth.HashPassword(temporary)
		if err != nil {
			return err
		}
		id := auth.RandomID("employee")
		ownerID := a.User.Owner()
		employee = domain.Employee{ID: id, OwnerID: ownerID, WashID: washID, Name: name, Position: position, Active: true, Phone: phone, UserID: id,
			TemporaryPassword: temporary}
		if _, err := tx.Exec(ctx, `insert into users (id, name, phone, role, owner_id, wash_id, password_hash, created_at)
			values ($1, $2, $3, 'EMPLOYEE', $4, $5, $6, $7)`, id, name, phone, ownerID, washID, hash, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into employees (id, owner_id, wash_id, name, position, phone, temporary_password)
			values ($1, $2, $3, $4, $5, $6, $7)`, id, ownerID, washID, name, position, phone, s.box.Seal(temporary))
		return err
	})
	return employee, err
}

// SetEmployeeActive: отключённый сотрудник сразу теряет все сессии.
func (s *Service) SetEmployeeActive(ctx context.Context, a *Actor, id string, active bool) error {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return err
	}
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		var ownerID string
		if err := tx.QueryRow(ctx, `select owner_id from employees where id = $1`, id).Scan(&ownerID); err != nil {
			if err == pgx.ErrNoRows {
				return domain.NotFound("Сотрудник не найден")
			}
			return err
		}
		if ownerID != a.User.Owner() {
			return domain.Forbidden("Нет доступа к этому сотруднику")
		}
		if _, err := tx.Exec(ctx, `update employees set active = $2 where id = $1`, id, active); err != nil {
			return err
		}
		if !active {
			_, err := tx.Exec(ctx, `delete from sessions where user_id = $1`, id)
			return err
		}
		return nil
	})
}

type AdminWashInput struct {
	Name        string   `json:"name"`
	Address     string   `json:"address"`
	Latitude    *float64 `json:"latitude"`
	Longitude   *float64 `json:"longitude"`
	Posts       int      `json:"posts"`
	Hours       string   `json:"hours"`
	Description string   `json:"description"`
}

// AdminUpdateWash — модератор исправляет данные мойки и после публикации: название, адрес, точку на карте, посты, часы.
func (s *Service) AdminUpdateWash(ctx context.Context, a *Actor, id string, in AdminWashInput) error {
	if err := requireRole(a, domain.RoleAdmin); err != nil {
		return err
	}
	name, address, hours, description := domain.Trim(in.Name), domain.Trim(in.Address), domain.Trim(in.Hours), domain.Trim(in.Description)
	switch {
	case domain.Len(name) < 2 || domain.Len(name) > 80:
		return domain.Invalid("Название должно содержать от 2 до 80 символов")
	case domain.Len(address) < 5 || domain.Len(address) > 160:
		return domain.Invalid("Адрес должен содержать от 5 до 160 символов")
	case in.Posts < 1 || in.Posts > 20:
		return domain.Invalid("Укажите от 1 до 20 постов")
	case !domain.IsValidWashHours(hours):
		return domain.Invalid("Введите время работы в формате ЧЧ:ММ–ЧЧ:ММ или «Круглосуточно»")
	case domain.Len(description) > 500:
		return domain.Invalid("Описание должно содержать до 500 символов")
	case in.Latitude == nil || in.Longitude == nil || *in.Latitude < -90 || *in.Latitude > 90 || *in.Longitude < -180 || *in.Longitude > 180:
		return domain.Invalid("Поставьте точку мойки на карте")
	}
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		wash, err := getWash(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := db.Lock(ctx, tx, ownerKey(wash.OwnerID)); err != nil {
			return err
		}
		if in.Posts < wash.Posts {
			var busy bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from appointments where wash_id = $1 and status = 'EXPECTED' and post > $2)`,
				id, in.Posts).Scan(&busy); err != nil {
				return err
			}
			if busy {
				return domain.Invalid("На убираемые посты есть записи. Сначала перенесите или отмените их")
			}
		}
		_, err = tx.Exec(ctx, `update washes set name = $2, address = $3, latitude = $4, longitude = $5, posts = $6, hours = $7,
			description = $8 where id = $1`, id, name, address, *in.Latitude, *in.Longitude, in.Posts, hours, description)
		return err
	})
}

func (s *Service) SetWashPublished(ctx context.Context, a *Actor, id string, published bool) error {
	if err := requireRole(a, domain.RoleAdmin); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `update washes set published = $2 where id = $1`, id, published)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.NotFound("Мойка не найдена")
	}
	return nil
}

func (s *Service) ResolveComplaint(ctx context.Context, a *Actor, id string) error {
	if err := requireRole(a, domain.RoleAdmin); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `update complaints set resolved = true where id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.NotFound("Жалоба не найдена")
	}
	return nil
}

// Reviews — отзывы мойки, новые сверху. Скрытые мойки видят только их владелец и администратор.
func (s *Service) Reviews(ctx context.Context, a *Actor, washID string) ([]domain.Review, error) {
	wash, err := getWash(ctx, s.pool, washID)
	if err != nil {
		return nil, err
	}
	if !wash.Published {
		visible := a != nil && a.User.Role == domain.RoleAdmin
		if a != nil && a.User.Role == domain.RoleOwner && !visible {
			if visible, err = mayManageWash(ctx, s.pool, a, washID); err != nil {
				return nil, err
			}
		}
		if !visible {
			return nil, domain.NotFound("Мойка не найдена")
		}
	}
	viewer := ""
	if a != nil {
		viewer = a.User.ID
	}
	return db.All[domain.Review](ctx, s.pool, `select id, wash_id, author, rating, created_at, text,
		case when user_id = $2 then user_id end as user_id, reply_text, reply_at, reply_by from reviews
		where wash_id = $1 order by created_at desc limit 200`, washID, viewer)
}

// SubmitReview — отзыв клиента после визита: оплаченная запись или принятый чек в этой мойке. Повторный отзыв заменяет прежний.
func (s *Service) SubmitReview(ctx context.Context, a *Actor, washID string, rating int, text string) (domain.Review, error) {
	if err := requireRole(a, domain.RoleClient); err != nil {
		return domain.Review{}, err
	}
	text = domain.Trim(text)
	if rating < 1 || rating > 5 {
		return domain.Review{}, domain.Invalid("Поставьте оценку от 1 до 5")
	}
	if domain.Len(text) > 1000 || domain.HasControl(strings.ReplaceAll(text, "\n", "")) {
		return domain.Review{}, domain.Invalid("Отзыв — до 1000 символов")
	}
	uid := a.User.ID
	review := domain.Review{WashID: washID, Author: a.User.Name, Rating: rating, Text: text, UserID: &uid}
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		if _, err := getWash(ctx, tx, washID); err != nil {
			return err
		}
		var visited bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from appointments where user_id = $1 and wash_id = $2 and status = 'COMPLETED')
			or exists(select 1 from receipt_claims where user_id = $1 and wash_id = $2 and approved)`, uid, washID).Scan(&visited); err != nil {
			return err
		}
		if !visited {
			return domain.Invalid("Отзыв можно оставить после визита в эту мойку")
		}
		review.ID, review.CreatedAt = auth.RandomID("review"), now
		return tx.QueryRow(ctx, `insert into reviews (id, wash_id, author, rating, created_at, text, user_id) values ($1, $2, $3, $4, $5, $6, $7)
			on conflict (wash_id, user_id) where user_id is not null do update set author = $3, rating = $4, created_at = $5, text = $6
			returning id`, review.ID, washID, review.Author, rating, now, text, uid).Scan(&review.ID)
	})
	return review, err
}

func (s *Service) OwnerReviews(ctx context.Context, a *Actor) ([]domain.Review, error) {
	if a == nil {
		return nil, domain.ErrSignIn
	}
	ownerID := ""
	switch a.User.Role {
	case domain.RoleOwner:
		ownerID = a.User.Owner()
	case domain.RoleAdmin:
	default:
		return nil, domain.ErrWrongRole
	}
	return db.All[domain.Review](ctx, s.pool, `select id, wash_id, author, rating, created_at, text, null as user_id, reply_text, reply_at, reply_by from reviews
		where ($1 = '' or wash_id in (select id from washes where owner_id = $1)) order by created_at desc limit 500`, ownerID)
}

func (s *Service) ReplyReview(ctx context.Context, a *Actor, reviewID, text string) (domain.Review, error) {
	if a == nil {
		return domain.Review{}, domain.ErrSignIn
	}
	if a.User.Role != domain.RoleOwner && a.User.Role != domain.RoleAdmin {
		return domain.Review{}, domain.ErrWrongRole
	}
	text = domain.Trim(text)
	if text == "" || domain.Len(text) > 1000 || domain.HasControl(strings.ReplaceAll(text, "\n", "")) {
		return domain.Review{}, domain.Invalid("Ответ должен быть от 1 до 1000 символов")
	}
	var result domain.Review
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		var washID string
		if err := tx.QueryRow(ctx, `select wash_id from reviews where id = $1`, reviewID).Scan(&washID); err != nil {
			return err
		}
		if a.User.Role == domain.RoleOwner {
			if err := requireManage(ctx, tx, a, washID); err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, `update reviews set reply_text = $2, reply_at = $3, reply_by = $4 where id = $1
			returning id, wash_id, author, rating, created_at, text, null as user_id, reply_text, reply_at, reply_by`, reviewID, text, now, a.User.ID).Scan(
			&result.ID, &result.WashID, &result.Author, &result.Rating, &result.CreatedAt, &result.Text, &result.UserID, &result.ReplyText, &result.ReplyAt, &result.ReplyBy)
	})
	return result, err
}

// ExportOperationsCSV — тот же формат, что и в Android-приложении (exportOperationsCsv).
// Формат тот же, что exportOperationsCSV в Android. Строки пишутся в out по мере чтения из базы: вся история сети в память не грузится.
// begin вызывается перед первой записью — после проверки прав, чтобы ошибка ещё могла уйти обычным JSON-ответом.
func (s *Service) ExportOperationsCSV(ctx context.Context, a *Actor, out io.Writer, begin func()) error {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx, `select o.id, o.created_at, o.type, o.amount, coalesce(u.name, ''), coalesce(w.name, ''),
		o.description, coalesce(o.actor_user_id, ''), o.payment_channel
		from wallet_operations o left join users u on u.id = o.user_id left join washes w on w.id = o.wash_id
		where o.owner_id = $1 order by o.created_at desc, o.id`, a.User.Owner())
	if err != nil {
		return err
	}
	defer rows.Close()
	begin()
	b := bufio.NewWriterSize(out, 32<<10)
	b.WriteString("id;дата;тип;сумма_руб;клиент;мойка;описание;исполнитель_id;канал\n")
	for rows.Next() {
		var id, typ, customer, wash, description, actor, channel string
		var createdAt int64
		var amount int
		if err := rows.Scan(&id, &createdAt, &typ, &amount, &customer, &wash, &description, &actor, &channel); err != nil {
			return err
		}
		fields := []string{id, time.UnixMilli(createdAt).UTC().Format("2006-01-02T15:04:05.000Z"), domain.OperationType(typ).Title(),
			fmt.Sprint(amount), customer, wash, description, actor, channel}
		for i, f := range fields {
			if i > 0 {
				b.WriteByte(';')
			}
			b.WriteString(csvCell(f))
		}
		if err := b.WriteByte('\n'); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return b.Flush()
}

// csvCell экранирует ячейку и защищает от формул в Excel (как csv() в Kotlin).
func csvCell(text string) string {
	if strings.HasPrefix(text, "=") || strings.HasPrefix(text, "+") || strings.HasPrefix(text, "-") || strings.HasPrefix(text, "@") {
		text = "'" + text
	}
	return `"` + strings.ReplaceAll(text, `"`, `""`) + `"`
}
