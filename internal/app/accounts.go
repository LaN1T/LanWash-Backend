package app

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

type userRow struct {
	domain.User
	PasswordHash string `db:"password_hash"`
}

type LoginResult struct {
	Token string       `json:"token,omitempty"`
	User  *domain.User `json:"user,omitempty"`
	// Accounts — несколько аккаунтов с этим телефоном и паролем: приложение просит выбрать один и повторяет вход с userId.
	Accounts []domain.User `json:"accounts,omitempty"`
	// CSRFToken — только для веб-входа с cookie-сессией (тогда Token в ответе нет).
	CSRFToken string `json:"csrfToken,omitempty"`
}

func validName(name string) error {
	return domain.Require(domain.Len(domain.Trim(name)) >= 2 && domain.Len(domain.Trim(name)) <= 60, "Введите имя от 2 до 60 символов")
}

// Register создаёт клиента. Бизнес-аккаунты создаются только через заявку и владельцем.
func (s *Service) Register(ctx context.Context, app App, name, phone, password string) (LoginResult, error) {
	if app != AppClient {
		return LoginResult{}, domain.Forbidden("Регистрация доступна только в приложении LanWash")
	}
	if err := validName(name); err != nil {
		return LoginResult{}, err
	}
	if !domain.IsValidPhone(phone) {
		return LoginResult{}, domain.Invalid("Введите российский номер телефона")
	}
	if !domain.IsValidPassword(password) {
		return LoginResult{}, domain.Invalid(domain.PasswordRule)
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return LoginResult{}, err
	}
	normalized := domain.NormalizePhone(phone)
	user := domain.User{ID: auth.RandomID("user"), Name: domain.Trim(name), Phone: normalized, Role: domain.RoleClient}
	var token string
	err = s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := db.Lock(ctx, tx, phoneKey(normalized)); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from users where phone = $1 and role = 'CLIENT' and not guest)`, normalized).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return domain.Invalid("Этот телефон уже зарегистрирован")
		}
		if _, err := tx.Exec(ctx, `insert into users (id, name, phone, role, password_hash, created_at) values ($1, $2, $3, 'CLIENT', $4, $5)`,
			user.ID, user.Name, user.Phone, hash, now); err != nil {
			return err
		}
		token, err = s.createSession(ctx, tx, user.ID, app, now)
		return err
	})
	if err != nil {
		return LoginResult{}, err
	}
	return LoginResult{Token: token, User: &user}, nil
}

// Login проверяет пароль. Если подходят несколько аккаунтов (например, владелец и сотрудник с одним телефоном),
// возвращает их список без входа; повторный вызов с userId входит в выбранный.
func (s *Service) Login(ctx context.Context, app App, phone, password, userID string) (LoginResult, error) {
	if !app.Valid() {
		return LoginResult{}, domain.Invalid("Неизвестное приложение")
	}
	rows, err := db.All[userRow](ctx, s.pool, `select `+userCols+`, password_hash from users where phone = $1 and not guest order by created_at`,
		domain.NormalizePhone(phone))
	if err != nil {
		return LoginResult{}, err
	}
	if len(rows) == 0 {
		if err := auth.BurnPasswordCheck(password); err != nil {
			return LoginResult{}, err
		}
		return LoginResult{}, domain.ErrBadCredential
	}
	var matches []domain.User
	for _, row := range rows {
		if userID != "" && row.ID != userID {
			continue
		}
		ok, err := auth.CheckPassword(password, row.PasswordHash)
		if err != nil {
			return LoginResult{}, err
		}
		if ok {
			matches = append(matches, row.User)
		}
	}
	if len(matches) == 0 {
		return LoginResult{}, domain.ErrBadCredential
	}
	var allowed []domain.User
	for _, u := range matches {
		if app.Allows(u.Role) {
			allowed = append(allowed, u)
		}
	}
	if len(allowed) == 0 {
		if app == AppClient {
			// Владелец или сотрудник может быть и клиентом: на тот же номер регистрируется отдельный аккаунт клиента.
			return LoginResult{}, domain.Forbidden("Это бизнес-аккаунт — он открывается в приложении LanWash Бизнес. " +
				"Чтобы записываться на мойку, зарегистрируйтесь как клиент на этот же номер")
		}
		return LoginResult{}, domain.Forbidden("Это аккаунт клиента. Войдите в приложение LanWash")
	}
	if len(allowed) > 1 {
		return LoginResult{Accounts: allowed}, nil
	}
	user := allowed[0]
	if err := checkEmployeeActive(ctx, s.pool, user); err != nil {
		return LoginResult{}, err
	}
	var token string
	err = db.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		token, err = s.createSession(ctx, tx, user.ID, app, s.Now())
		return err
	})
	if err != nil {
		return LoginResult{}, err
	}
	return LoginResult{Token: token, User: &user}, nil
}

func (s *Service) createSession(ctx context.Context, tx pgx.Tx, userID string, app App, now int64) (string, error) {
	token, hash, err := auth.NewToken()
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `insert into sessions (token_hash, user_id, app, created_at, last_used_at, expires_at) values ($1, $2, $3, $4, $4, $5)`,
		hash, userID, string(app), now, now+s.cfg.SessionTTL.Milliseconds())
	return token, err
}

func checkEmployeeActive(ctx context.Context, q db.Q, u domain.User) error {
	if u.Role != domain.RoleEmployee {
		return nil
	}
	var active bool
	err := q.QueryRow(ctx, `select coalesce((select active from employees where id = $1), false)`, u.ID).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return domain.ErrEmployeeOff
	}
	return nil
}

// Authenticate находит пользователя по токену и продлевает сессию (скользящий срок).
func (s *Service) Authenticate(ctx context.Context, token string) (*Actor, error) {
	if token == "" {
		return nil, domain.ErrSignIn
	}
	hash := auth.HashToken(token)
	now := s.Now()
	var app string
	var lastUsed int64
	row, err := db.One[userRow](ctx, s.pool, `select u.`+userCols+`, '' as password_hash from users u where u.id = (
		select user_id from sessions where token_hash = $1 and expires_at > $2 and created_at > $3)`,
		hash, now, now-MaxSessionAge.Milliseconds())
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, domain.ErrSignIn
	}
	if err := s.pool.QueryRow(ctx, `select app, last_used_at from sessions where token_hash = $1`, hash).Scan(&app, &lastUsed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrSignIn
		}
		return nil, err
	}
	if err := checkEmployeeActive(ctx, s.pool, row.User); err != nil {
		return nil, err
	}
	if now-lastUsed > 60*60*1000 {
		_, _ = s.pool.Exec(ctx, `update sessions set last_used_at = $2, expires_at = $3 where token_hash = $1`,
			hash, now, now+s.cfg.SessionTTL.Milliseconds())
	}
	return &Actor{User: row.User, App: App(app), SessionHash: hash}, nil
}

func (s *Service) Logout(ctx context.Context, a *Actor) error {
	_, err := s.pool.Exec(ctx, `delete from sessions where token_hash = $1`, a.SessionHash)
	return err
}

func (s *Service) UpdateProfile(ctx context.Context, a *Actor, name, phone string) (domain.User, error) {
	if err := validName(name); err != nil {
		return domain.User{}, err
	}
	if !domain.IsValidPhone(phone) {
		return domain.User{}, domain.Invalid("Введите российский номер телефона")
	}
	normalized := domain.NormalizePhone(phone)
	user := a.User
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := db.Lock(ctx, tx, phoneKey(normalized), phoneKey(a.User.Phone)); err != nil {
			return err
		}
		// Смена имени присылает тот же номер: у клиента и владельца на одном телефоне это не конфликт.
		if normalized != a.User.Phone {
			var taken bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from users where phone = $1 and id <> $2)`, normalized, a.User.ID).Scan(&taken); err != nil {
				return err
			}
			if taken {
				return domain.Invalid("Этот телефон уже зарегистрирован")
			}
		}
		user.Name, user.Phone = domain.Trim(name), normalized
		if _, err := tx.Exec(ctx, `update users set name = $2, phone = $3 where id = $1`, user.ID, user.Name, user.Phone); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update employees set name = $2, phone = $3 where id = $1`, user.ID, user.Name, user.Phone)
		return err
	})
	return user, err
}

// ChangePassword меняет пароль и закрывает остальные сессии пользователя.
func (s *Service) ChangePassword(ctx context.Context, a *Actor, current, next string) error {
	var hash string
	if err := s.pool.QueryRow(ctx, `select password_hash from users where id = $1`, a.User.ID).Scan(&hash); err != nil {
		return err
	}
	ok, err := auth.CheckPassword(current, hash)
	if err != nil {
		return err
	}
	if !ok {
		return domain.Invalid("Текущий пароль неверен")
	}
	if !domain.IsValidPassword(next) {
		return domain.Invalid(domain.PasswordRule)
	}
	newHash, err := auth.HashPassword(next)
	if err != nil {
		return err
	}
	return db.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update users set password_hash = $2, pass_epoch = pass_epoch + 1 where id = $1`, a.User.ID, newHash); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from sessions where user_id = $1 and token_hash <> $2`, a.User.ID, a.SessionHash); err != nil {
			return err
		}
		if a.User.Role == domain.RoleEmployee {
			// Сотрудник сменил выданный пароль — владельцу его больше не показываем.
			_, err := tx.Exec(ctx, `update employees set temporary_password = '' where id = $1`, a.User.ID)
			return err
		}
		if a.User.Role != domain.RoleOwner {
			return nil
		}
		// Временный пароль из одобренной заявки больше не нужен.
		_, err := tx.Exec(ctx, `update wash_applications set temporary_password = '' where temporary_password <> ''
			and (existing_owner_id = $1 or wash_id in (select id from washes where owner_id = $1))`, a.User.Owner())
		return err
	})
}

// CreateAdmin — служебная команда lanwashctl: администраторы не регистрируются через приложения.
func (s *Service) CreateAdmin(ctx context.Context, name, phone, password string) (domain.User, error) {
	if err := validName(name); err != nil {
		return domain.User{}, err
	}
	if !domain.IsValidPhone(phone) {
		return domain.User{}, domain.Invalid("Введите российский номер телефона")
	}
	if !domain.IsValidPassword(password) {
		return domain.User{}, domain.Invalid(domain.PasswordRule)
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return domain.User{}, err
	}
	user := domain.User{ID: auth.RandomID("admin"), Name: domain.Trim(name), Phone: domain.NormalizePhone(phone), Role: domain.RoleAdmin}
	err = s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := db.Lock(ctx, tx, phoneKey(user.Phone)); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from users where phone = $1 and role = 'ADMIN')`, user.Phone).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return domain.Invalid("Администратор с этим телефоном уже есть")
		}
		_, err := tx.Exec(ctx, `insert into users (id, name, phone, role, password_hash, created_at) values ($1, $2, $3, 'ADMIN', $4, $5)`,
			user.ID, user.Name, user.Phone, hash, now)
		return err
	})
	return user, err
}
