package app

import (
	"context"
	"crypto/rand"
	"fmt"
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

func (s *Service) UpdateLoyaltyRules(ctx context.Context, a *Actor, in domain.LoyaltyRules) error {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return err
	}
	in.OwnerID = a.User.Owner()
	if err := domain.ValidateRules(in); err != nil {
		return err
	}
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := db.Lock(ctx, tx, ownerKey(in.OwnerID)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into loyalty_rules (`+rulesCols+`) values ($1, $2, $3, $4, $5)
			on conflict (owner_id) do update set cashback_percent = $2, max_spend_percent = $3, validity_days = $4, subscription_price = $5`,
			in.OwnerID, in.CashbackPercent, in.MaxSpendPercent, in.ValidityDays, in.SubscriptionPrice)
		return err
	})
}

type EmployeeInput struct {
	Name              string `json:"name"`
	Position          string `json:"position"`
	Phone             string `json:"phone"`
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
		if !domain.IsValidPassword(in.TemporaryPassword) {
			return domain.Invalid("Временный пароль слишком простой")
		}
		hash, err := auth.HashPassword(in.TemporaryPassword)
		if err != nil {
			return err
		}
		id := auth.RandomID("employee")
		ownerID := a.User.Owner()
		employee = domain.Employee{ID: id, OwnerID: ownerID, WashID: washID, Name: name, Position: position, Active: true, Phone: phone, UserID: id}
		if _, err := tx.Exec(ctx, `insert into users (id, name, phone, role, owner_id, wash_id, password_hash, created_at)
			values ($1, $2, $3, 'EMPLOYEE', $4, $5, $6, $7)`, id, name, phone, ownerID, washID, hash, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into employees (id, owner_id, wash_id, name, position, phone) values ($1, $2, $3, $4, $5, $6)`,
			id, ownerID, washID, name, position, phone)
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
		if a != nil && !visible {
			if visible, err = mayManageWash(ctx, s.pool, a, washID); err != nil {
				return nil, err
			}
		}
		if !visible {
			return nil, domain.NotFound("Мойка не найдена")
		}
	}
	return db.All[domain.Review](ctx, s.pool, `select id, wash_id, author, rating, created_at, text from reviews
		where wash_id = $1 order by created_at desc limit 200`, washID)
}

// ExportOperationsCSV — тот же формат, что и в Android-приложении (exportOperationsCsv).
func (s *Service) ExportOperationsCSV(ctx context.Context, a *Actor) (string, error) {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return "", err
	}
	rows, err := s.pool.Query(ctx, `select o.id, o.created_at, o.type, o.amount, coalesce(u.name, ''), coalesce(w.name, ''),
		o.description, coalesce(o.actor_user_id, ''), o.payment_channel
		from wallet_operations o left join users u on u.id = o.user_id left join washes w on w.id = o.wash_id
		where o.owner_id = $1 order by o.created_at desc, o.id`, a.User.Owner())
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	b.WriteString("id;дата;тип;сумма_руб;клиент;мойка;описание;исполнитель_id;канал\n")
	for rows.Next() {
		var id, typ, customer, wash, description, actor, channel string
		var createdAt int64
		var amount int
		if err := rows.Scan(&id, &createdAt, &typ, &amount, &customer, &wash, &description, &actor, &channel); err != nil {
			return "", err
		}
		fields := []string{id, time.UnixMilli(createdAt).UTC().Format("2006-01-02T15:04:05.000Z"), domain.OperationType(typ).Title(),
			fmt.Sprint(amount), customer, wash, description, actor, channel}
		for i, f := range fields {
			if i > 0 {
				b.WriteByte(';')
			}
			b.WriteString(csvCell(f))
		}
		b.WriteByte('\n')
	}
	return b.String(), rows.Err()
}

// csvCell экранирует ячейку и защищает от формул в Excel (как csv() в Kotlin).
func csvCell(text string) string {
	if strings.HasPrefix(text, "=") || strings.HasPrefix(text, "+") || strings.HasPrefix(text, "-") || strings.HasPrefix(text, "@") {
		text = "'" + text
	}
	return `"` + strings.ReplaceAll(text, `"`, `""`) + `"`
}
