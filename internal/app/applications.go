package app

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

type ApplicationInput struct {
	ContactName   string                          `json:"contactName"`
	Phone         string                          `json:"phone"`
	ContactPhone  string                          `json:"contactPhone"`
	WashName      string                          `json:"washName"`
	Address       string                          `json:"address"`
	Posts         int                             `json:"posts"`
	Services      []domain.WashApplicationService `json:"services"`
	LogoMediaID   *string                         `json:"logoMediaId"`
	PhotoMediaIDs []string                        `json:"photoMediaIds"`
	Description   string                          `json:"description"`
	CoverMediaID  *string                         `json:"coverMediaId"`
}

func validateServiceInfo(name string, price, duration int, durationOptional bool) error {
	if domain.Len(domain.Trim(name)) < 2 || domain.Len(domain.Trim(name)) > 60 {
		return domain.Invalid("Название услуги должно содержать от 2 до 60 символов")
	}
	if price < 1 || price > 100_000 {
		return domain.Invalid("Стоимость должна быть от 1 до 100 000 ₽")
	}
	if !(durationOptional && duration == 0) && (duration < 5 || duration > 480) {
		return domain.Invalid("Длительность должна быть от 5 до 480 минут")
	}
	return nil
}

// SubmitApplication — заявка на подключение мойки. Подать её может владелец (новая мойка в сеть) или любой без входа.
func (s *Service) SubmitApplication(ctx context.Context, a *Actor, in ApplicationInput) (domain.WashApplication, error) {
	washName, address, description := domain.Trim(in.WashName), domain.Trim(in.Address), domain.Trim(in.Description)
	switch {
	case domain.Len(washName) < 2 || domain.Len(washName) > 80:
		return domain.WashApplication{}, domain.Invalid("Название должно содержать от 2 до 80 символов")
	case domain.Len(address) < 5 || domain.Len(address) > 160:
		return domain.WashApplication{}, domain.Invalid("Адрес должен содержать от 5 до 160 символов")
	case in.Posts < 1 || in.Posts > 20:
		return domain.WashApplication{}, domain.Invalid("Укажите от 1 до 20 постов")
	case len(in.Services) == 0:
		return domain.WashApplication{}, domain.Invalid("Добавьте хотя бы одну услугу")
	case len(in.Services) > 50:
		return domain.WashApplication{}, domain.Invalid("Добавьте не больше 50 услуг")
	case domain.Len(description) > 500:
		return domain.WashApplication{}, domain.Invalid("Описание должно содержать до 500 символов")
	case len(in.PhotoMediaIDs) > 10:
		return domain.WashApplication{}, domain.Invalid("Добавьте не больше 10 фотографий")
	}
	services := make([]domain.WashApplicationService, 0, len(in.Services))
	for _, svc := range in.Services {
		if err := validateServiceInfo(svc.Name, svc.Price, svc.DurationMinutes, true); err != nil {
			return domain.WashApplication{}, err
		}
		if domain.Len(domain.Trim(svc.Description)) > 200 {
			return domain.WashApplication{}, domain.Invalid("Описание услуги должно содержать до 200 символов")
		}
		services = append(services, domain.WashApplicationService{Name: domain.Trim(svc.Name), Price: svc.Price,
			Description: domain.Trim(svc.Description), Extra: svc.Extra, DurationMinutes: svc.DurationMinutes})
	}
	app := domain.WashApplication{ID: auth.RandomID("wash-application"), WashName: washName, Address: address, Posts: in.Posts,
		Services: services, Status: domain.ApplicationPending, Description: description, PhotoPaths: []string{}}
	if contactPhone := domain.Trim(in.ContactPhone); contactPhone != "" {
		if !domain.IsValidPhone(contactPhone) {
			return domain.WashApplication{}, domain.Invalid("Введите российский номер телефона мойки")
		}
		app.ContactPhone = domain.NormalizePhone(contactPhone)
	}
	// claimToken отдаётся только в этом ответе; в базе — его хэш. По нему заявитель один раз получит временный пароль.
	claimToken, claimHash, err := auth.NewToken()
	if err != nil {
		return domain.WashApplication{}, err
	}
	app.ClaimToken = claimToken
	var applicant *string
	if a != nil && a.User.Role == domain.RoleOwner {
		owner := a.User.Owner()
		app.ContactName, app.Phone, app.ExistingOwnerID = a.User.Name, a.User.Phone, &owner
		applicant = &a.User.ID
	} else {
		if err := validName(in.ContactName); err != nil {
			return domain.WashApplication{}, err
		}
		if !domain.IsValidPhone(in.Phone) {
			return domain.WashApplication{}, domain.Invalid("Введите российский номер телефона")
		}
		app.ContactName, app.Phone = domain.Trim(in.ContactName), domain.NormalizePhone(in.Phone)
		if a != nil {
			applicant = &a.User.ID
		}
	}
	err = s.write(ctx, func(tx pgx.Tx, now int64) error {
		attach := func(id *string, kind string) (*string, error) {
			if id == nil {
				return nil, nil
			}
			if err := attachMedia(ctx, tx, a, *id, kind); err != nil {
				return nil, err
			}
			return strPtr("media:" + *id), nil
		}
		var err error
		if app.LogoPath, err = attach(in.LogoMediaID, "logo"); err != nil {
			return err
		}
		if app.CoverPath, err = attach(in.CoverMediaID, "cover"); err != nil {
			return err
		}
		photos := make([]string, 0, len(in.PhotoMediaIDs))
		for _, id := range in.PhotoMediaIDs {
			if _, err := attach(&id, "application"); err != nil {
				return err
			}
			photos = append(photos, id)
			app.PhotoPaths = append(app.PhotoPaths, "media:"+id)
		}
		app.CreatedAt = now
		_, err = tx.Exec(ctx, `insert into wash_applications (id, applicant_id, contact_name, phone, contact_phone, wash_name, address, posts, services,
			logo_media, photo_media, status, created_at, existing_owner_id, description, cover_media, claim_hash)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'PENDING', $12, $13, $14, $15, $16)`,
			app.ID, applicant, app.ContactName, app.Phone, app.ContactPhone, app.WashName, app.Address, app.Posts, app.Services,
			in.LogoMediaID, photos, now, app.ExistingOwnerID, app.Description, in.CoverMediaID, claimHash)
		return err
	})
	return app, err
}

// publicApplications прячет временный пароль: в снимке и по ids он не отдаётся, только флаг готовности.
func publicApplications(apps []domain.WashApplication, now int64) []domain.WashApplication {
	for i := range apps {
		a := &apps[i]
		a.CredentialsReady = a.Status == domain.ApplicationApproved && a.TemporaryPassword != "" && a.HasClaim &&
			a.CredentialsExpiresAt != nil && *a.CredentialsExpiresAt > now
		a.TemporaryPassword = ""
		if a.PhotoPaths == nil {
			a.PhotoPaths = []string{}
		}
	}
	return apps
}

// LookupApplications — статус заявок по их id. Id знает только устройство, с которого заявку подали.
// Ответ без персональных данных и без пароля: пароль выдаёт ClaimCredentials по claimToken.
func (s *Service) LookupApplications(ctx context.Context, ids []string) ([]domain.WashApplication, error) {
	if len(ids) > 20 {
		ids = ids[:20]
	}
	apps, err := db.All[domain.WashApplication](ctx, s.pool, `select `+applicationCols+` from wash_applications where id = any($1)`, ids)
	if err != nil {
		return nil, err
	}
	apps = publicApplications(apps, s.Now())
	for i := range apps {
		apps[i].ContactName, apps[i].Phone = "", ""
	}
	return apps, nil
}

type Credentials struct {
	Phone             string `json:"phone"`
	TemporaryPassword string `json:"temporaryPassword"`
}

var errCredentialsGone = &domain.Error{Status: 410,
	Message: "Пароль уже получен или срок его выдачи истёк. Напишите в поддержку — администратор выдаст новый"}

// ClaimCredentials выдаёт временный пароль владельца один раз — тому, у кого есть claimToken из ответа на подачу заявки.
func (s *Service) ClaimCredentials(ctx context.Context, id, claimToken string) (Credentials, error) {
	var out Credentials
	err := db.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		now := s.Now()
		var phone, sealed string
		var hash []byte
		var expires *int64
		err := tx.QueryRow(ctx, `select phone, temporary_password, claim_hash, credentials_expires_at from wash_applications
			where id = $1 and status = 'APPROVED' for update`, id).Scan(&phone, &sealed, &hash, &expires)
		if errors.Is(err, pgx.ErrNoRows) {
			return errCredentialsGone
		}
		if err != nil {
			return err
		}
		if len(hash) == 0 || subtle.ConstantTimeCompare(hash, auth.HashToken(claimToken)) != 1 || sealed == "" ||
			expires == nil || *expires <= now {
			return errCredentialsGone
		}
		out = Credentials{Phone: phone, TemporaryPassword: s.box.Open(sealed)}
		if out.TemporaryPassword == "" {
			return errCredentialsGone
		}
		_, err = tx.Exec(ctx, `update wash_applications set temporary_password = '', credentials_claimed_at = $2 where id = $1`, id, now)
		return err
	})
	return out, err
}

// ReissueOwnerPassword — администратор выдаёт владельцу из одобренной заявки новый временный пароль.
// Старый пароль перестаёт работать, сессии владельца закрываются. Пароль показывается администратору один раз и не хранится.
func (s *Service) ReissueOwnerPassword(ctx context.Context, a *Actor, id string) (Credentials, error) {
	if err := requireRole(a, domain.RoleAdmin); err != nil {
		return Credentials{}, err
	}
	var out Credentials
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		var ownerID, phone string
		err := tx.QueryRow(ctx, `select w.owner_id, u.phone from wash_applications app
			join washes w on w.id = app.wash_id join users u on u.id = w.owner_id and u.role = 'OWNER'
			where app.id = $1 and app.status = 'APPROVED'`, id).Scan(&ownerID, &phone)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.NotFound("Заявка не одобрена или владелец не найден")
		}
		if err != nil {
			return err
		}
		temporary := auth.TemporaryPassword()
		hash, err := auth.HashPassword(temporary)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update users set password_hash = $2 where id = $1`, ownerID, hash); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from sessions where user_id = $1`, ownerID); err != nil {
			return err
		}
		// Невыданный пароль из заявки больше не действует.
		if _, err := tx.Exec(ctx, `update wash_applications set temporary_password = '' where id = $1`, id); err != nil {
			return err
		}
		out = Credentials{Phone: phone, TemporaryPassword: temporary}
		return nil
	})
	return out, err
}

type DecisionInput struct {
	Approve   bool     `json:"approve"`
	Reason    string   `json:"reason"`
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
}

type ApplicationEdit struct {
	ContactName string `json:"contactName"`
	WashName    string `json:"washName"`
	Address     string `json:"address"`
	Posts       int    `json:"posts"`
	Description string `json:"description"`
}

// UpdateApplication — модератор исправляет заявку перед решением: адрес, название, число постов, описание.
func (s *Service) UpdateApplication(ctx context.Context, a *Actor, id string, in ApplicationEdit) error {
	if err := requireRole(a, domain.RoleAdmin); err != nil {
		return err
	}
	contact, name, address, description := domain.Trim(in.ContactName), domain.Trim(in.WashName), domain.Trim(in.Address), domain.Trim(in.Description)
	switch {
	case domain.Len(contact) < 2 || domain.Len(contact) > 60:
		return domain.Invalid("Введите имя от 2 до 60 символов")
	case domain.Len(name) < 2 || domain.Len(name) > 80:
		return domain.Invalid("Название должно содержать от 2 до 80 символов")
	case domain.Len(address) < 5 || domain.Len(address) > 160:
		return domain.Invalid("Адрес должен содержать от 5 до 160 символов")
	case in.Posts < 1 || in.Posts > 20:
		return domain.Invalid("Укажите от 1 до 20 постов")
	case domain.Len(description) > 500:
		return domain.Invalid("Описание должно содержать до 500 символов")
	}
	tag, err := s.pool.Exec(ctx, `update wash_applications set contact_name = $2, wash_name = $3, address = $4, posts = $5, description = $6
		where id = $1 and status = 'PENDING'`, id, contact, name, address, in.Posts, description)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.Invalid("Заявка не найдена или уже рассмотрена")
	}
	return nil
}

// DecideApplication: одобрение создаёт мойку с услугами и, для нового владельца, его аккаунт с временным паролем.
func (s *Service) DecideApplication(ctx context.Context, a *Actor, id string, in DecisionInput) error {
	if err := requireRole(a, domain.RoleAdmin); err != nil {
		return err
	}
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		app, err := db.One[domain.WashApplication](ctx, tx, `select `+applicationCols+` from wash_applications where id = $1 for update`, id)
		if err != nil {
			return err
		}
		if app == nil {
			return domain.NotFound("Заявка не найдена")
		}
		if app.Status != domain.ApplicationPending {
			return domain.Invalid("Заявка уже рассмотрена")
		}
		if !in.Approve {
			reason := domain.Trim(in.Reason)
			if reason == "" {
				return domain.Invalid("Укажите причину отклонения")
			}
			_, err := tx.Exec(ctx, `update wash_applications set status = 'REJECTED', rejection_reason = $2 where id = $1`, id, reason)
			return err
		}
		if in.Latitude == nil || in.Longitude == nil {
			return domain.Invalid("Поставьте точку мойки на карте")
		}
		if *in.Latitude < -90 || *in.Latitude > 90 || *in.Longitude < -180 || *in.Longitude > 180 {
			return domain.Invalid("Поставьте точку мойки на карте")
		}
		if err := db.Lock(ctx, tx, phoneKey(app.Phone)); err != nil {
			return err
		}
		ownerID, temporary := "", ""
		if app.ExistingOwnerID != nil {
			ownerID = *app.ExistingOwnerID
			var published int
			if err := tx.QueryRow(ctx, `select count(*)::int from washes where owner_id = $1 and published`, ownerID).Scan(&published); err != nil {
				return err
			}
			if published > 0 {
				network, err := db.One[domain.WashNetwork](ctx, tx, `select `+networkCols+` from networks where owner_id = $1 and active order by created_at desc limit 1`, ownerID)
				if err != nil {
					return err
				}
				if network == nil || !network.ActiveAt(now) {
					return domain.Invalid("Владельцу нужно активировать тариф «Сеть» перед публикацией следующей мойки")
				}
			}
		} else {
			var taken bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from users where phone = $1 and role = 'OWNER')`, app.Phone).Scan(&taken); err != nil {
				return err
			}
			if taken {
				return domain.Invalid("Владелец с этим телефоном уже зарегистрирован")
			}
			ownerID = auth.RandomID("owner")
			temporary = auth.TemporaryPassword()
			hash, err := auth.HashPassword(temporary)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into users (id, name, phone, role, owner_id, password_hash, created_at)
				values ($1, $2, $3, 'OWNER', $1, $4, $5)`, ownerID, app.ContactName, app.Phone, hash, now); err != nil {
				return err
			}
		}
		washID := auth.RandomID("wash")
		mediaID := func(path *string) *string {
			if path == nil {
				return nil
			}
			return strPtr(strings.TrimPrefix(*path, "media:"))
		}
		if _, err := tx.Exec(ctx, `insert into washes (id, owner_id, name, address, latitude, longitude, posts, published, logo_media,
			description, cover_media, contact_phone, created_at) values ($1, $2, $3, $4, $5, $6, $7, true, $8, $9, $10, $11, $12)`,
			washID, ownerID, app.WashName, app.Address, *in.Latitude, *in.Longitude, app.Posts, mediaID(app.LogoPath),
			app.Description, mediaID(app.CoverPath), app.ContactPhone, now); err != nil {
			return err
		}
		for i, svc := range app.Services {
			duration := svc.DurationMinutes
			if duration == 0 {
				duration = 40
				if svc.Extra {
					duration = 15
				}
			}
			if _, err := tx.Exec(ctx, `insert into services (id, wash_id, name, description, price, duration_minutes, extra, position)
				values ($1, $2, $3, $4, $5, $6, $7, $8)`, fmt.Sprintf("%s-s%d", washID, i), washID, svc.Name, svc.Description,
				svc.Price, duration, svc.Extra, i); err != nil {
				return err
			}
		}
		var expires *int64
		if temporary != "" {
			expires = new(int64)
			*expires = now + domain.CredentialsTTL
		}
		_, err = tx.Exec(ctx, `update wash_applications set status = 'APPROVED', latitude = $2, longitude = $3, wash_id = $4,
			temporary_password = $5, credentials_expires_at = $6 where id = $1`, id, *in.Latitude, *in.Longitude, washID,
			s.box.Seal(temporary), expires)
		return err
	})
}
