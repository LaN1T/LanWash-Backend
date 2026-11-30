package app

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

type ScheduleResponse struct {
	Wash         domain.Wash                   `json:"wash"`
	Appointments []domain.Appointment          `json:"appointments"`
	Employees    []domain.Employee             `json:"employees"`
	Availability []domain.EmployeeAvailability `json:"availability"`
	Users        []domain.User                 `json:"users"`
	Cars         []domain.Car                  `json:"cars"`
	Services     []domain.Service              `json:"services"`
}

func requireScheduleManage(ctx context.Context, q db.Q, a *Actor, washID string) error {
	if a == nil {
		return domain.ErrSignIn
	}
	if a.User.Role == domain.RoleAdmin {
		return nil
	}
	return requireManage(ctx, q, a, washID)
}

func (s *Service) Schedule(ctx context.Context, a *Actor, washID, from, to string) (ScheduleResponse, error) {
	var result ScheduleResponse
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		q := tx
		if err := cancelStale(ctx, q, now, "", washID); err != nil {
			return err
		}
		wash, err := getWash(ctx, q, washID)
		if err != nil {
			return err
		}
		if err := requireScheduleManage(ctx, q, a, washID); err != nil {
			return err
		}
		fromDay, err := domain.AvailabilityDay(from, now)
		if err != nil {
			return err
		}
		toDay, err := domain.AvailabilityDay(to, now)
		if err != nil {
			return err
		}
		if toDay < fromDay || toDay-fromDay > 31*domain.DayMillis {
			return domain.Invalid("Диапазон расписания должен быть не больше 31 дня")
		}
		result.Wash = *wash
		if err := load(ctx, q, &result.Appointments, `select `+appointmentCols+` from appointments a
			where a.wash_id = $1 and a.start_at < $3 and a.start_at + a.duration_minutes * 60000 > $2 order by a.start_at`, washID, fromDay, toDay+domain.DayMillis); err != nil {
			return err
		}
		if err := load(ctx, q, &result.Employees, `select `+employeeCols+` from employees where wash_id = $1 order by name`, washID); err != nil {
			return err
		}
		if err := load(ctx, q, &result.Availability, `select `+availabilityCols+` from employee_availability
			where day >= $2 and day < $3 and employee_id in (select id from employees where wash_id = $1) order by day, employee_id`, washID, fromDay, toDay+domain.DayMillis); err != nil {
			return err
		}
		if err := load(ctx, q, &result.Services, `select `+serviceCols+` from services where wash_id = $1 order by position, id`, washID); err != nil {
			return err
		}
		userIDs, carIDs := map[string]bool{}, map[string]bool{}
		for _, appointment := range result.Appointments {
			userIDs[appointment.UserID] = true
			carIDs[appointment.CarID] = true
		}
		users, cars := make([]string, 0, len(userIDs)), make([]string, 0, len(carIDs))
		for id := range userIDs {
			users = append(users, id)
		}
		for id := range carIDs {
			cars = append(cars, id)
		}
		if err := load(ctx, q, &result.Users, `select `+userCols+` from users where id = any($1)`, users); err != nil {
			return err
		}
		return load(ctx, q, &result.Cars, `select `+carCols+` from cars where id = any($1)`, cars)
	})
	return result, err
}

type ScheduleClientResponse struct {
	User *domain.User `json:"user"`
	Cars []domain.Car `json:"cars"`
}

func (s *Service) ScheduleClient(ctx context.Context, a *Actor, washID, phone string) (ScheduleClientResponse, error) {
	var result ScheduleClientResponse
	err := func() error {
		if _, err := getWash(ctx, s.pool, washID); err != nil {
			return err
		}
		if err := requireScheduleManage(ctx, s.pool, a, washID); err != nil {
			return err
		}
		if !domain.IsValidPhone(phone) {
			return domain.Invalid("Введите полный номер телефона клиента")
		}
		user, err := db.One[domain.User](ctx, s.pool, `select `+userCols+` from users where phone = $1 and role = 'CLIENT' and not guest`, domain.NormalizePhone(phone))
		if err != nil {
			return err
		}
		result.User = user
		if user == nil {
			result.Cars = []domain.Car{}
			return nil
		}
		return load(ctx, s.pool, &result.Cars, `select `+carCols+` from cars where user_id = $1 order by is_default desc, created_at`, user.ID)
	}()
	return result, err
}

type ManagedClientInput struct {
	Name   string `json:"name"`
	Phone  string `json:"phone"`
	Brand  string `json:"brand"`
	Model  string `json:"model"`
	Plate  string `json:"plate"`
	Region string `json:"region"`
}

type ManagedClientResponse struct {
	User domain.User  `json:"user"`
	Cars []domain.Car `json:"cars"`
}

func (s *Service) CreateManagedClient(ctx context.Context, a *Actor, washID string, in ManagedClientInput) (ManagedClientResponse, error) {
	var result ManagedClientResponse
	name := domain.Trim(in.Name)
	if err := validName(name); err != nil {
		return result, err
	}
	if !domain.IsValidPhone(in.Phone) {
		return result, domain.Invalid("Введите полный номер телефона клиента")
	}
	car, err := validatedCar(in.Brand, in.Model, in.Plate, in.Region)
	if err != nil {
		return result, err
	}
	phone := domain.NormalizePhone(in.Phone)
	user := domain.User{ID: auth.RandomID("user"), Name: name, Phone: phone, Role: domain.RoleClient, Guest: true}
	car.ID = auth.RandomID("car")
	car.UserID = user.ID
	car.IsDefault = true
	err = s.write(ctx, func(tx pgx.Tx, now int64) error {
		if _, err := getWash(ctx, tx, washID); err != nil {
			return err
		}
		if err := requireScheduleManage(ctx, tx, a, washID); err != nil {
			return err
		}
		if err := db.Lock(ctx, tx, phoneKey(phone)); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from users where phone = $1 and role = 'CLIENT' and not guest)`, phone).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return domain.Invalid("Клиент с таким телефоном уже зарегистрирован. Найдите его ещё раз")
		}
		existing, err := db.One[domain.User](ctx, tx, `select `+userCols+` from users where phone = $1 and role = 'CLIENT' and guest order by created_at limit 1`, phone)
		if err != nil {
			return err
		}
		if existing != nil {
			cars := []domain.Car{}
			if err := load(ctx, tx, &cars, `select `+carCols+` from cars where user_id = $1 order by is_default desc, created_at`, existing.ID); err != nil {
				return err
			}
			result = ManagedClientResponse{User: *existing, Cars: cars}
			return nil
		}
		hash, err := auth.HashPassword(auth.RandomID("guest"))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into users (id, name, phone, role, guest, password_hash, created_at) values ($1, $2, $3, 'CLIENT', true, $4, $5)`,
			user.ID, user.Name, user.Phone, hash, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into cars (id, user_id, brand, model, plate, region, is_default, created_at)
			values ($1, $2, $3, $4, $5, $6, true, $7)`, car.ID, car.UserID, car.Brand, car.Model, car.Plate, car.Region, now); err != nil {
			return err
		}
		result = ManagedClientResponse{User: user, Cars: []domain.Car{car}}
		return nil
	})
	return result, err
}

type AvailabilityInput struct {
	Day         string                    `json:"day"`
	Status      domain.AvailabilityStatus `json:"status"`
	StartMinute *int                      `json:"startMinute"`
	EndMinute   *int                      `json:"endMinute"`
	Note        string                    `json:"note"`
}

func scheduleEmployee(ctx context.Context, q db.Q, a *Actor, employeeID string) (*domain.Employee, error) {
	employee, err := db.One[domain.Employee](ctx, q, `select `+employeeCols+` from employees where id = $1`, employeeID)
	if err != nil {
		return nil, err
	}
	if employee == nil {
		return nil, domain.NotFound("Сотрудник не найден")
	}
	if a.User.Role == domain.RoleAdmin {
		return employee, nil
	}
	if a.User.Role == domain.RoleEmployee && a.User.ID != employeeID {
		return nil, domain.Forbidden("Можно менять только свою доступность")
	}
	if err := requireScheduleManage(ctx, q, a, employee.WashID); err != nil {
		return nil, err
	}
	return employee, nil
}

func (s *Service) SetAvailability(ctx context.Context, a *Actor, employeeID string, in AvailabilityInput) (domain.EmployeeAvailability, error) {
	var result domain.EmployeeAvailability
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		if _, err := scheduleEmployee(ctx, tx, a, employeeID); err != nil {
			return err
		}
		day, err := domain.AvailabilityDay(in.Day, now)
		if err != nil {
			return err
		}
		if !domain.ValidAvailabilityStatus(in.Status) {
			return domain.Invalid("Некорректный статус доступности")
		}
		if err := domain.ValidateAvailabilityShift(in.Status, in.StartMinute, in.EndMinute); err != nil {
			return err
		}
		note := strings.TrimSpace(in.Note)
		if utf8.RuneCountInString(note) > 200 {
			return domain.Invalid("Комментарий не должен быть длиннее 200 символов")
		}
		_, err = tx.Exec(ctx, `insert into employee_availability (employee_id, day, status, start_minute, end_minute, note, updated_at, updated_by)
			values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict (employee_id, day) do update set
			status = excluded.status, start_minute = excluded.start_minute, end_minute = excluded.end_minute,
			note = excluded.note, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			employeeID, day, in.Status, in.StartMinute, in.EndMinute, note, now, a.User.ID)
		if err != nil {
			return err
		}
		result = domain.EmployeeAvailability{EmployeeID: employeeID, Day: day, Status: in.Status, StartMinute: in.StartMinute, EndMinute: in.EndMinute, Note: note, UpdatedAt: now, UpdatedBy: a.User.ID}
		return nil
	})
	return result, err
}

func (s *Service) DeleteAvailability(ctx context.Context, a *Actor, employeeID, dayValue string) error {
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		if _, err := scheduleEmployee(ctx, tx, a, employeeID); err != nil {
			return err
		}
		day, err := domain.AvailabilityDay(dayValue, now)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `delete from employee_availability where employee_id = $1 and day = $2`, employeeID, day)
		return err
	})
}

type ManagedAppointmentInput struct {
	WashID     string   `json:"washId"`
	ClientID   string   `json:"clientId"`
	CarID      string   `json:"carId"`
	ServiceIDs []string `json:"serviceIds"`
	StartAt    int64    `json:"startAt"`
	Post       int      `json:"post"`
}

func (s *Service) CreateManagedAppointment(ctx context.Context, a *Actor, in ManagedAppointmentInput) (domain.Appointment, error) {
	var booking domain.Appointment
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		ownerID, err := washOwnerID(ctx, tx, in.WashID)
		if err != nil {
			return err
		}
		client, err := db.One[domain.User](ctx, tx, `select `+userCols+` from users where id = $1 and role = 'CLIENT'`, in.ClientID)
		if err != nil {
			return err
		}
		if client == nil {
			return domain.Invalid("Выберите зарегистрированного клиента")
		}
		if err := db.Lock(ctx, tx, ownerKey(ownerID), userKey(client.ID)); err != nil {
			return err
		}
		wash, err := getWash(ctx, tx, in.WashID)
		if err != nil {
			return err
		}
		if err := requireScheduleManage(ctx, tx, a, wash.ID); err != nil {
			return err
		}
		if err := cancelStale(ctx, tx, now, client.ID, ""); err != nil {
			return err
		}
		if err := cancelStale(ctx, tx, now, "", wash.ID); err != nil {
			return err
		}
		if !wash.Open {
			return domain.Invalid("Мойка сейчас недоступна для записи")
		}
		if err := domain.ValidateScheduleTime(in.StartAt, 60, now); err != nil {
			return err
		}
		car, err := db.One[domain.Car](ctx, tx, `select `+carCols+` from cars where id = $1 and user_id = $2`, in.CarID, client.ID)
		if err != nil {
			return err
		}
		if car == nil {
			return domain.Invalid("Выберите автомобиль клиента")
		}
		services, err := db.All[domain.Service](ctx, tx, `select `+serviceCols+` from services where wash_id = $1 order by position, id`, wash.ID)
		if err != nil {
			return err
		}
		selected, ok := domain.SelectServices(services, wash.ID, in.ServiceIDs)
		if !ok {
			return domain.Invalid("Выберите одну основную услугу")
		}
		duration, total := 0, 0
		for _, service := range selected {
			duration += service.DurationMinutes
			total += service.Price
		}
		if err := domain.ValidateScheduleTime(in.StartAt, duration, now); err != nil {
			return err
		}
		dayStart := domain.StartOfDay(in.StartAt)
		dayAppointments, err := db.All[domain.Appointment](ctx, tx, `select `+appointmentCols+` from appointments a
			where a.wash_id = $1 and a.status <> 'CANCELLED' and a.start_at < $3 and a.start_at + a.duration_minutes * 60000 > $2`,
			wash.ID, dayStart, dayStart+2*domain.DayMillis)
		if err != nil {
			return err
		}
		post := in.Post
		if post == 0 {
			post = domain.AvailablePost(*wash, dayAppointments, in.StartAt, duration)
		} else if !domain.PostAvailable(*wash, dayAppointments, post, in.StartAt, duration) {
			return domain.Invalid("Выбранный пост занят на это время")
		}
		if post == 0 {
			return domain.Invalid("Все посты заняты на это время")
		}
		var overlap bool
		var upcoming int
		if err := tx.QueryRow(ctx, `select exists(select 1 from appointments where user_id = $1 and status = 'EXPECTED'
			and $2 < start_at + duration_minutes * 60000 and start_at < $3), (select count(*)::int from appointments where user_id = $1 and status = 'EXPECTED')`,
			client.ID, in.StartAt, in.StartAt+int64(duration)*60_000).Scan(&overlap, &upcoming); err != nil {
			return err
		}
		if overlap {
			return domain.Invalid("У клиента уже есть запись на это время")
		}
		if upcoming >= domain.MaxUpcomingBookings {
			return domain.Invalid("У клиента слишком много предстоящих записей")
		}
		rules, err := rulesFor(ctx, tx, wash.OwnerID)
		if err != nil {
			return err
		}
		quotes := make([]domain.BookedService, 0, len(selected))
		ids := make([]string, 0, len(selected))
		for _, service := range selected {
			quotes = append(quotes, domain.BookedService{ID: service.ID, Name: service.Name, Price: service.Price})
			ids = append(ids, service.ID)
		}
		booking = domain.Appointment{ID: auth.RandomID("booking"), UserID: client.ID, WashID: wash.ID, CarID: car.ID,
			ServiceIDs: ids, StartAt: in.StartAt, DurationMinutes: duration, Total: total, Status: domain.StatusExpected, Post: post,
			ServiceQuotes: quotes, CarTitle: car.Title(), CarPlate: car.Plate, CarRegion: car.Region, LoyaltyRulesQuote: &rules}
		_, err = tx.Exec(ctx, `insert into appointments (id, user_id, wash_id, car_id, service_ids, start_at, duration_minutes, total,
			bonus_spend, status, post, service_quotes, car_title, car_plate, car_region, loyalty_rules_quote, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, 0, 'EXPECTED', $9, $10, $11, $12, $13, $14, $15)`,
			booking.ID, booking.UserID, booking.WashID, booking.CarID, booking.ServiceIDs, booking.StartAt, booking.DurationMinutes,
			booking.Total, booking.Post, booking.ServiceQuotes, booking.CarTitle, booking.CarPlate, booking.CarRegion, booking.LoyaltyRulesQuote, now)
		return err
	})
	return booking, err
}

type RescheduleInput struct {
	StartAt int64 `json:"startAt"`
	Post    int   `json:"post"`
}

func (s *Service) RescheduleAppointment(ctx context.Context, a *Actor, id string, in RescheduleInput) (domain.Appointment, error) {
	var result domain.Appointment
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		booking, err := getAppointment(ctx, tx, id)
		if err != nil {
			return err
		}
		ownerID, err := washOwnerID(ctx, tx, booking.WashID)
		if err != nil {
			return err
		}
		if err := db.Lock(ctx, tx, ownerKey(ownerID), userKey(booking.UserID)); err != nil {
			return err
		}
		wash, err := getWash(ctx, tx, booking.WashID)
		if err != nil {
			return err
		}
		if err := requireScheduleManage(ctx, tx, a, wash.ID); err != nil {
			return err
		}
		if err := cancelStale(ctx, tx, now, "", wash.ID); err != nil {
			return err
		}
		if booking, err = getAppointment(ctx, tx, id); err != nil {
			return err
		}
		if booking.Status != domain.StatusExpected {
			return domain.Invalid("Перенести можно только ожидающую запись")
		}
		if err := domain.ValidateScheduleTime(in.StartAt, booking.DurationMinutes, now); err != nil {
			return err
		}
		dayStart := domain.StartOfDay(in.StartAt)
		dayAppointments, err := db.All[domain.Appointment](ctx, tx, `select `+appointmentCols+` from appointments a
			where a.wash_id = $1 and a.status <> 'CANCELLED' and a.id <> $2 and a.start_at < $4 and a.start_at + a.duration_minutes * 60000 > $3`,
			wash.ID, booking.ID, dayStart, dayStart+2*domain.DayMillis)
		if err != nil {
			return err
		}
		post := in.Post
		if post == 0 {
			post = booking.Post
		}
		if !domain.PostAvailable(*wash, dayAppointments, post, in.StartAt, booking.DurationMinutes) {
			return domain.Invalid("Выбранный пост занят на это время")
		}
		var overlap bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from appointments where user_id = $1 and id <> $2 and status = 'EXPECTED'
			and $3 < start_at + duration_minutes * 60000 and start_at < $4)`, booking.UserID, booking.ID, in.StartAt, in.StartAt+int64(booking.DurationMinutes)*60_000).Scan(&overlap); err != nil {
			return err
		}
		if overlap {
			return domain.Invalid("У клиента уже есть другая запись на это время")
		}
		if _, err := tx.Exec(ctx, `update appointments set start_at = $2, post = $3 where id = $1`, booking.ID, in.StartAt, post); err != nil {
			return err
		}
		booking.StartAt, booking.Post = in.StartAt, post
		result = *booking
		return nil
	})
	return result, err
}
