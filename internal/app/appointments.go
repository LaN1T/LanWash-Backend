package app

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

type CreateAppointmentInput struct {
	WashID     string   `json:"washId"`
	CarID      string   `json:"carId"`
	ServiceIDs []string `json:"serviceIds"`
	StartAt    int64    `json:"startAt"`
	BonusSpend int      `json:"bonusSpend"`
}

func getAppointment(ctx context.Context, q db.Q, id string) (*domain.Appointment, error) {
	appt, err := db.One[domain.Appointment](ctx, q, `select `+appointmentCols+` from appointments a where a.id = $1`, id)
	if err != nil {
		return nil, err
	}
	if appt == nil {
		return nil, domain.NotFound("Запись не найдена")
	}
	return appt, nil
}

// availableBalance — бонусы клиента в сети за вычетом зарезервированных активными записями (AppSnapshot.availableBonusBalance).
func availableBalance(ctx context.Context, q db.Q, userID, ownerID, excludeID string, now int64) (lots []domain.BonusLot, reserved int, err error) {
	// Сначала сжечь истёкшие бонусы и снять резерв неявок этого клиента — как SnapshotMaintenance перед транзакцией в Kotlin.
	if err = expireLots(ctx, q, now, userID, ownerID); err != nil {
		return nil, 0, err
	}
	if err = cancelStale(ctx, q, now, userID, ""); err != nil {
		return nil, 0, err
	}
	lots, err = db.All[domain.BonusLot](ctx, q, `select `+lotCols+` from bonus_lots where user_id = $1 and owner_id = $2 for update`, userID, ownerID)
	if err != nil {
		return nil, 0, err
	}
	err = q.QueryRow(ctx, `select coalesce(sum(a.bonus_spend), 0)::int from appointments a join washes w on w.id = a.wash_id
		where a.user_id = $1 and w.owner_id = $2 and a.status = 'EXPECTED' and a.start_at >= $3 and a.id <> $4`,
		userID, ownerID, domain.StartOfDay(now), excludeID).Scan(&reserved)
	return lots, reserved, err
}

func washOwnerID(ctx context.Context, q db.Q, washID string) (string, error) {
	var ownerID string
	err := q.QueryRow(ctx, `select owner_id from washes where id = $1`, washID).Scan(&ownerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.NotFound("Мойка не найдена")
	}
	return ownerID, err
}

func (s *Service) CreateAppointment(ctx context.Context, a *Actor, in CreateAppointmentInput) (domain.Appointment, error) {
	if err := requireRole(a, domain.RoleClient); err != nil {
		return domain.Appointment{}, err
	}
	var booking domain.Appointment
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		ownerID, err := washOwnerID(ctx, tx, in.WashID)
		if err != nil {
			return err
		}
		if err := db.Lock(ctx, tx, ownerKey(ownerID), userKey(a.User.ID)); err != nil {
			return err
		}
		wash, err := getWash(ctx, tx, in.WashID)
		if err != nil {
			return err
		}
		// Неявки освобождают посты и время клиента до того, как считаются свободные слоты и пересечения.
		if err := cancelStale(ctx, tx, now, a.User.ID, ""); err != nil {
			return err
		}
		if err := cancelStale(ctx, tx, now, "", wash.ID); err != nil {
			return err
		}
		if !wash.Published || !wash.Open {
			return domain.Invalid("Мойка сейчас недоступна для записи")
		}
		car, err := db.One[domain.Car](ctx, tx, `select `+carCols+` from cars where id = $1 and user_id = $2`, in.CarID, a.User.ID)
		if err != nil {
			return err
		}
		if car == nil {
			return domain.Invalid("Выберите свой автомобиль")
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
		for _, svc := range selected {
			duration += svc.DurationMinutes
			total += svc.Price
		}
		dayStart := domain.StartOfDay(in.StartAt)
		dayAppointments, err := db.All[domain.Appointment](ctx, tx, `select `+appointmentCols+` from appointments a
			where a.wash_id = $1 and a.status <> 'CANCELLED' and a.start_at < $3 and a.start_at + a.duration_minutes * 60000 > $2`,
			wash.ID, dayStart, dayStart+2*domain.DayMillis)
		if err != nil {
			return err
		}
		if !slices.Contains(domain.AvailableSlots(*wash, services, dayAppointments, in.StartAt, in.ServiceIDs, now), in.StartAt) {
			return domain.Invalid("Это время уже занято или недоступно")
		}
		if in.StartAt >= domain.StartOfDay(now)+domain.BookingHorizonDays*domain.DayMillis {
			return domain.Invalid(fmt.Sprintf("Записаться можно не дальше чем на %d дней вперёд", domain.BookingHorizonDays))
		}
		var overlap bool
		var upcoming int
		if err := tx.QueryRow(ctx, `select exists(select 1 from appointments where user_id = $1 and status = 'EXPECTED'
			and $2 < start_at + duration_minutes * 60000 and start_at < $3),
			(select count(*)::int from appointments where user_id = $1 and status = 'EXPECTED')`,
			a.User.ID, in.StartAt, in.StartAt+int64(duration)*60_000).Scan(&overlap, &upcoming); err != nil {
			return err
		}
		if overlap {
			return domain.Invalid("У вас уже есть запись на это время")
		}
		if upcoming >= domain.MaxUpcomingBookings {
			return domain.Invalid(fmt.Sprintf("У вас уже %d предстоящих записей. Отмените ненужную, чтобы записаться снова",
				domain.MaxUpcomingBookings))
		}
		rules, err := rulesFor(ctx, tx, wash.OwnerID)
		if err != nil {
			return err
		}
		lots, reserved, err := availableBalance(ctx, tx, a.User.ID, wash.OwnerID, "", now)
		if err != nil {
			return err
		}
		balance := max(domain.WalletBalance(lots, a.User.ID, wash.OwnerID, now)-reserved, 0)
		limit, err := domain.MaxSpend(total, balance, rules)
		if err != nil {
			return err
		}
		if in.BonusSpend < 0 || in.BonusSpend > limit {
			return domain.Invalid("Превышен лимит списания или бонусы уже зарезервированы")
		}
		quotes := make([]domain.BookedService, 0, len(selected))
		ids := make([]string, 0, len(selected))
		for _, svc := range selected {
			quotes = append(quotes, domain.BookedService{ID: svc.ID, Name: svc.Name, Price: svc.Price})
			ids = append(ids, svc.ID)
		}
		booking = domain.Appointment{ID: auth.RandomID("booking"), UserID: a.User.ID, WashID: wash.ID, CarID: car.ID,
			ServiceIDs: ids, StartAt: in.StartAt, DurationMinutes: duration, Total: total, BonusSpend: in.BonusSpend,
			Status: domain.StatusExpected, Post: domain.AvailablePost(*wash, dayAppointments, in.StartAt, duration),
			ServiceQuotes: quotes, CarTitle: car.Title(), CarPlate: car.Plate, CarRegion: car.Region, LoyaltyRulesQuote: &rules}
		_, err = tx.Exec(ctx, `insert into appointments (id, user_id, wash_id, car_id, service_ids, start_at, duration_minutes, total,
			bonus_spend, status, post, service_quotes, car_title, car_plate, car_region, loyalty_rules_quote, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'EXPECTED', $10, $11, $12, $13, $14, $15, $16)`,
			booking.ID, booking.UserID, booking.WashID, booking.CarID, booking.ServiceIDs, booking.StartAt, booking.DurationMinutes,
			booking.Total, booking.BonusSpend, booking.Post, booking.ServiceQuotes, booking.CarTitle, booking.CarPlate,
			booking.CarRegion, booking.LoyaltyRulesQuote, now)
		return err
	})
	return booking, err
}

func (s *Service) CancelAppointment(ctx context.Context, a *Actor, id string) error {
	if a == nil {
		return domain.ErrSignIn
	}
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		booking, err := getAppointment(ctx, tx, id)
		if err != nil {
			return err
		}
		wash, err := getWash(ctx, tx, booking.WashID)
		if err != nil {
			return err
		}
		if err := db.Lock(ctx, tx, ownerKey(wash.OwnerID)); err != nil {
			return err
		}
		if booking.UserID != a.User.ID {
			if err := requireScheduleManage(ctx, tx, a, booking.WashID); err != nil {
				return err
			}
		}
		var status domain.AppointmentStatus
		if err := tx.QueryRow(ctx, `select status from appointments where id = $1`, id).Scan(&status); err != nil {
			return err
		}
		if status == domain.StatusCompleted {
			return domain.Invalid("Завершённую мойку нельзя отменить")
		}
		if status == domain.StatusCancelled {
			return nil
		}
		reason := domain.CancelByWash
		if booking.UserID == a.User.ID {
			reason = domain.CancelByClient
		}
		_, err = tx.Exec(ctx, `update appointments set status = 'CANCELLED', cancel_reason = $2 where id = $1`, id, reason)
		return err
	})
}

type CompleteInput struct {
	ExpectedMoneyPaid *int                  `json:"expectedMoneyPaid"`
	PaymentChannel    domain.PaymentChannel `json:"paymentChannel"`
	ExpectedQuote     *domain.PaymentQuote  `json:"expectedQuote"`
}

// quoteFor — AppSnapshot.paymentQuote: пересчёт оплаты по актуальным бонусам и правилам на момент записи.
func quoteFor(ctx context.Context, q db.Q, booking domain.Appointment, ownerID string, now int64) (domain.PaymentQuote, domain.LoyaltyRules, []domain.BonusLot, error) {
	rules := domain.LoyaltyRules{}
	if booking.LoyaltyRulesQuote != nil {
		rules = *booking.LoyaltyRulesQuote
	} else {
		var err error
		if rules, err = rulesFor(ctx, q, ownerID); err != nil {
			return domain.PaymentQuote{}, rules, nil, err
		}
	}
	lots, reserved, err := availableBalance(ctx, q, booking.UserID, ownerID, booking.ID, now)
	if err != nil {
		return domain.PaymentQuote{}, rules, nil, err
	}
	quote, err := domain.Quote(booking, rules, lots, reserved, now)
	return quote, rules, lots, err
}

func (s *Service) CompleteAppointment(ctx context.Context, a *Actor, id string, in CompleteInput) (domain.Appointment, error) {
	var result domain.Appointment
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		booking, err := getAppointment(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := requireCashier(ctx, tx, a, booking.WashID); err != nil {
			return err
		}
		wash, err := getWash(ctx, tx, booking.WashID)
		if err != nil {
			return err
		}
		if err := db.Lock(ctx, tx, ownerKey(wash.OwnerID)); err != nil {
			return err
		}
		if err := cancelStale(ctx, tx, now, "", wash.ID); err != nil {
			return err
		}
		if booking, err = getAppointment(ctx, tx, id); err != nil {
			return err
		}
		result = *booking
		if booking.Status == domain.StatusCompleted {
			return nil
		}
		if booking.Status != domain.StatusExpected {
			return domain.Invalid("Отменённую запись нельзя завершить")
		}
		// Клиент мог перепутать день и приехать раньше: запись на сегодня или на будущий день проводится как визит сейчас.
		if !domain.IsReservationActive(*booking, now) {
			return domain.Invalid("Подтвердить можно запись на сегодня или на будущие дни")
		}
		quote, rules, lots, err := quoteFor(ctx, tx, *booking, wash.OwnerID, now)
		if err != nil {
			return err
		}
		if in.ExpectedMoneyPaid != nil && *in.ExpectedMoneyPaid != quote.MoneyPaid {
			return domain.Conflict("Сумма оплаты изменилась. Откройте подтверждение заново")
		}
		if in.ExpectedQuote != nil && !in.ExpectedQuote.Equal(quote) {
			return domain.Conflict("Условия оплаты изменились. Откройте подтверждение заново")
		}
		if in.ExpectedMoneyPaid == nil && in.ExpectedQuote == nil && quote.BonusSpend != booking.BonusSpend {
			return domain.Conflict("Бонусы истекли. Проверьте актуальную сумму оплаты перед подтверждением")
		}
		actorID := a.User.ID
		washID := wash.ID
		if booking.SubscriptionID != nil {
			sub, err := db.One[domain.Subscription](ctx, tx, `select `+subscriptionCols+` from subscriptions where id = $1 for update`, *booking.SubscriptionID)
			if err != nil {
				return err
			}
			if sub == nil || sub.UserID != booking.UserID || sub.OwnerID != wash.OwnerID || sub.RemainingVisits <= 0 || sub.ExpiresAt <= now {
				return domain.Invalid("Абонемент недоступен. Клиент может выбрать оплату на мойке")
			}
			if _, err := tx.Exec(ctx, `update subscriptions set remaining_visits = remaining_visits - 1 where id = $1`, sub.ID); err != nil {
				return err
			}
			if err := insertOperations(ctx, tx, []domain.WalletOperation{{ID: "payment:" + booking.ID, UserID: booking.UserID,
				OwnerID: wash.OwnerID, Type: domain.OpPayment, CreatedAt: now, Description: "Мойка по абонементу · " + wash.Name,
				SourceID: booking.ID, WashID: &washID, ActorUserID: &actorID, PaymentChannel: domain.ChannelSubscription}}); err != nil {
				return err
			}
			result.Status, result.CompletedAt, result.BonusSpend, result.Cashback = domain.StatusCompleted, &now, 0, 0
		} else {
			switch in.PaymentChannel {
			case domain.ChannelCashier, domain.ChannelCash, domain.ChannelCashierCard:
			default:
				return domain.Invalid("Выберите канал оплаты на кассе")
			}
			if err := settle(ctx, tx, lots, domain.SettleInput{UserID: booking.UserID, OwnerID: wash.OwnerID, WashID: wash.ID,
				SourceID: booking.ID, Total: booking.Total, BonusSpend: quote.BonusSpend, Now: now, Description: "Мойка · " + wash.Name,
				Rules: rules, ActorUserID: &actorID, Channel: in.PaymentChannel}); err != nil {
				return err
			}
			result.Status, result.CompletedAt, result.BonusSpend, result.Cashback = domain.StatusCompleted, &now, quote.BonusSpend, quote.Cashback
		}
		if result.ArrivedAt == nil {
			result.ArrivedAt = &now
		}
		_, err = tx.Exec(ctx, `update appointments set status = 'COMPLETED', completed_at = $2, bonus_spend = $3, cashback = $4,
			arrived_at = coalesce(arrived_at, $2) where id = $1`, id, now, result.BonusSpend, result.Cashback)
		return err
	})
	return result, err
}

// SetArrival — сотрудник отмечает, что машина заехала в бокс (или снимает отметку, если ошибся).
// Без отметки запись отменяется через NoShowMinutes после начала.
func (s *Service) SetArrival(ctx context.Context, a *Actor, id string, arrived bool) (domain.Appointment, error) {
	var result domain.Appointment
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		booking, err := getAppointment(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := requireCashier(ctx, tx, a, booking.WashID); err != nil {
			return err
		}
		// Неявку, которую тикер ещё не успел отменить, отметить заездом уже нельзя — как и раньше.
		if err := cancelStale(ctx, tx, now, "", booking.WashID); err != nil {
			return err
		}
		if booking, err = getAppointment(ctx, tx, id); err != nil {
			return err
		}
		if booking.Status != domain.StatusExpected {
			return domain.Invalid("Отметить заезд можно только у ожидающей записи")
		}
		if !domain.IsReservationActive(*booking, now) {
			return domain.Invalid("Отметить заезд можно у записи на сегодня или на будущие дни")
		}
		result = *booking
		if arrived {
			if booking.ArrivedAt != nil {
				return nil
			}
			result.ArrivedAt = &now
		} else {
			result.ArrivedAt = nil
		}
		_, err = tx.Exec(ctx, `update appointments set arrived_at = $2 where id = $1`, id, result.ArrivedAt)
		return err
	})
	return result, err
}

type WalkInInput struct {
	// Pass — суточный QR клиента (lanwash:pass:…). ClientID — постоянный QR из приложений 1.4, только при LegacyClientQR.
	Pass           string                `json:"pass"`
	ClientID       string                `json:"clientId"`
	ServiceIDs     []string              `json:"serviceIds"`
	BonusSpend     int                   `json:"bonusSpend"`
	PaymentChannel domain.PaymentChannel `json:"paymentChannel"`
	SubscriptionID string                `json:"subscriptionId"`
}

// CompleteWalkIn — визит без записи по личному QR клиента: сотрудник выбирает услуги, принимает оплату, клиенту начисляется кешбэк.
func (s *Service) CompleteWalkIn(ctx context.Context, a *Actor, in WalkInInput) (domain.Appointment, error) {
	if err := requireRole(a, domain.RoleEmployee); err != nil {
		return domain.Appointment{}, err
	}
	if a.User.WashID == nil {
		return domain.Appointment{}, domain.Forbidden("Сотрудник не привязан к мойке")
	}
	if in.Pass != "" {
		clientID, err := s.clientFromPass(ctx, in.Pass)
		if err != nil {
			return domain.Appointment{}, err
		}
		in.ClientID = clientID
	} else if !s.cfg.LegacyClientQR {
		return domain.Appointment{}, errLegacyClientQR
	}
	washID := *a.User.WashID
	var visit domain.Appointment
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := requireCashier(ctx, tx, a, washID); err != nil {
			return err
		}
		wash, err := getWash(ctx, tx, washID)
		if err != nil {
			return err
		}
		if err := db.Lock(ctx, tx, ownerKey(wash.OwnerID), userKey(in.ClientID)); err != nil {
			return err
		}
		if err := cancelStale(ctx, tx, now, in.ClientID, ""); err != nil {
			return err
		}
		client, err := db.One[domain.User](ctx, tx, `select `+userCols+` from users where id = $1 and role = 'CLIENT'`, in.ClientID)
		if err != nil {
			return err
		}
		if client == nil {
			return domain.NotFound("Клиент не найден. Попросите показать личный QR из приложения LanWash")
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
		quotes := make([]domain.BookedService, 0, len(selected))
		ids := make([]string, 0, len(selected))
		for _, svc := range selected {
			duration += svc.DurationMinutes
			total += svc.Price
			quotes = append(quotes, domain.BookedService{ID: svc.ID, Name: svc.Name, Price: svc.Price})
			ids = append(ids, svc.ID)
		}
		rules, err := rulesFor(ctx, tx, wash.OwnerID)
		if err != nil {
			return err
		}
		actorID := a.User.ID
		visit = domain.Appointment{ID: auth.RandomID("visit"), UserID: client.ID, WashID: wash.ID, ServiceIDs: ids, StartAt: now,
			DurationMinutes: duration, Total: total, Status: domain.StatusCompleted, CompletedAt: &now, ServiceQuotes: quotes,
			LoyaltyRulesQuote: &rules, ArrivedAt: &now, WalkIn: true}
		if in.SubscriptionID != "" {
			sub, err := db.One[domain.Subscription](ctx, tx, `select `+subscriptionCols+` from subscriptions where id = $1 for update`, in.SubscriptionID)
			if err != nil {
				return err
			}
			if sub == nil || sub.UserID != client.ID || sub.OwnerID != wash.OwnerID || sub.ExpiresAt <= now {
				return domain.Invalid("Абонемент не подходит для этой мойки или истёк")
			}
			var reservations int
			if err := tx.QueryRow(ctx, `select count(*)::int from appointments where subscription_id = $1 and status = 'EXPECTED'
				and start_at >= $2`, sub.ID, domain.StartOfDay(now)).Scan(&reservations); err != nil {
				return err
			}
			if sub.RemainingVisits <= reservations {
				return domain.Invalid("Все оставшиеся мойки абонемента уже зарезервированы")
			}
			if len(selected) != 1 || selected[0].Extra || total > sub.MaxVisitTotal {
				return domain.Invalid(fmt.Sprintf("Абонемент покрывает одну основную услугу до %d ₽ без дополнительных", sub.MaxVisitTotal))
			}
			if _, err := tx.Exec(ctx, `update subscriptions set remaining_visits = remaining_visits - 1 where id = $1`, sub.ID); err != nil {
				return err
			}
			visit.SubscriptionID = &sub.ID
			if err := insertOperations(ctx, tx, []domain.WalletOperation{{ID: "payment:" + visit.ID, UserID: client.ID,
				OwnerID: wash.OwnerID, Type: domain.OpPayment, CreatedAt: now, Description: "Мойка по абонементу · " + wash.Name,
				SourceID: visit.ID, WashID: &washID, ActorUserID: &actorID, PaymentChannel: domain.ChannelSubscription}}); err != nil {
				return err
			}
		} else {
			switch in.PaymentChannel {
			case domain.ChannelCashier, domain.ChannelCash, domain.ChannelCashierCard:
			default:
				return domain.Invalid("Выберите канал оплаты на кассе")
			}
			lots, reserved, err := availableBalance(ctx, tx, client.ID, wash.OwnerID, "", now)
			if err != nil {
				return err
			}
			balance := max(domain.WalletBalance(lots, client.ID, wash.OwnerID, now)-reserved, 0)
			limit, err := domain.MaxSpend(total, balance, rules)
			if err != nil {
				return err
			}
			if in.BonusSpend < 0 || in.BonusSpend > limit {
				return domain.Invalid("Превышен лимит списания или бонусы уже зарезервированы")
			}
			cashback, err := domain.Cashback(total, in.BonusSpend, rules)
			if err != nil {
				return err
			}
			if err := settle(ctx, tx, lots, domain.SettleInput{UserID: client.ID, OwnerID: wash.OwnerID, WashID: wash.ID,
				SourceID: visit.ID, Total: total, BonusSpend: in.BonusSpend, Now: now, Description: "Визит без записи · " + wash.Name,
				Rules: rules, ActorUserID: &actorID, Channel: in.PaymentChannel}); err != nil {
				return err
			}
			visit.BonusSpend, visit.Cashback = in.BonusSpend, cashback
		}
		_, err = tx.Exec(ctx, `insert into appointments (id, user_id, wash_id, car_id, service_ids, start_at, duration_minutes, total,
			bonus_spend, cashback, status, post, completed_at, service_quotes, subscription_id, loyalty_rules_quote, arrived_at, walk_in, created_at)
			values ($1, $2, $3, '', $4, $5, $6, $7, $8, $9, 'COMPLETED', 0, $5, $10, $11, $12, $5, true, $5)`,
			visit.ID, visit.UserID, visit.WashID, visit.ServiceIDs, now, visit.DurationMinutes, visit.Total, visit.BonusSpend, visit.Cashback,
			visit.ServiceQuotes, visit.SubscriptionID, visit.LoyaltyRulesQuote)
		return err
	})
	return visit, err
}

// ClientCard — то, что нужно кассиру для визита без записи.
type ClientCard struct {
	Users         []domain.User         `json:"users"`
	BonusLots     []domain.BonusLot     `json:"bonusLots"`
	Subscriptions []domain.Subscription `json:"subscriptions"`
	Appointments  []domain.Appointment  `json:"appointments"`
}

// ClientCard — карточка клиента по постоянному QR из приложений 1.4; работает, только пока включён LegacyClientQR.
func (s *Service) ClientCard(ctx context.Context, a *Actor, clientID string) (ClientCard, error) {
	if err := requireRole(a, domain.RoleEmployee); err != nil {
		return ClientCard{}, err
	}
	if !s.cfg.LegacyClientQR {
		return ClientCard{}, errLegacyClientQR
	}
	return s.clientCard(ctx, a, clientID)
}

// clientCard — данные клиента для визита без записи: имя, бонусы и абонементы в сети сотрудника, активные записи (для резерва бонусов).
func (s *Service) clientCard(ctx context.Context, a *Actor, clientID string) (ClientCard, error) {
	card := ClientCard{Users: []domain.User{}, BonusLots: []domain.BonusLot{}, Subscriptions: []domain.Subscription{}, Appointments: []domain.Appointment{}}
	if err := requireRole(a, domain.RoleEmployee); err != nil {
		return card, err
	}
	if a.User.WashID == nil || a.User.OwnerID == nil {
		return card, domain.Forbidden("Сотрудник не привязан к мойке")
	}
	if err := requireCashier(ctx, s.pool, a, *a.User.WashID); err != nil {
		return card, err
	}
	ownerID, now := *a.User.OwnerID, s.Now()
	if err := load(ctx, s.pool, &card.Users, `select `+userCols+` from users where id = $1 and role = 'CLIENT'`, clientID); err != nil {
		return card, err
	}
	if len(card.Users) == 0 {
		return card, domain.NotFound("Клиент не найден. Попросите показать личный QR из приложения LanWash")
	}
	if err := load(ctx, s.pool, &card.BonusLots, `select `+lotCols+` from bonus_lots where user_id = $1 and owner_id = $2`, clientID, ownerID); err != nil {
		return card, err
	}
	if err := load(ctx, s.pool, &card.Subscriptions, `select `+subscriptionCols+` from subscriptions where user_id = $1 and owner_id = $2
		and expires_at > $3 and remaining_visits > 0`, clientID, ownerID, now); err != nil {
		return card, err
	}
	err := load(ctx, s.pool, &card.Appointments, `select `+appointmentCols+` from appointments a where a.user_id = $1 and a.status = 'EXPECTED'
		and a.start_at >= $2 and a.wash_id in (select id from washes where owner_id = $3)`, clientID, domain.StartOfDay(now), ownerID)
	return card, err
}

// settle проводит оплату по бонусному счёту, если она ещё не проведена (идемпотентность по "payment:<sourceId>").
func settle(ctx context.Context, tx pgx.Tx, lots []domain.BonusLot, in domain.SettleInput) error {
	var done bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from wallet_operations where id = $1)`, "payment:"+in.SourceID).Scan(&done); err != nil {
		return err
	}
	if done {
		return nil
	}
	result, err := domain.Settle(lots, in)
	if err != nil {
		return err
	}
	for _, lot := range result.Changed {
		if _, err := tx.Exec(ctx, `update bonus_lots set remaining = $2 where id = $1`, lot.ID, lot.Remaining); err != nil {
			return err
		}
	}
	if lot := result.NewLot; lot != nil {
		if _, err := tx.Exec(ctx, `insert into bonus_lots (id, user_id, owner_id, amount, remaining, expires_at, created_at)
			values ($1, $2, $3, $4, $5, $6, $7)`, lot.ID, lot.UserID, lot.OwnerID, lot.Amount, lot.Remaining, lot.ExpiresAt, lot.CreatedAt); err != nil {
			return err
		}
	}
	return insertOperations(ctx, tx, result.Operations)
}

func insertOperations(ctx context.Context, tx pgx.Tx, ops []domain.WalletOperation) error {
	for _, op := range ops {
		if _, err := tx.Exec(ctx, `insert into wallet_operations (`+operationCols+`) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			op.ID, op.UserID, op.OwnerID, op.Type, op.Amount, op.CreatedAt, op.Description, op.SourceID, op.WashID, op.ActorUserID,
			op.PaymentChannel); err != nil {
			return err
		}
	}
	return nil
}

// UseSubscription переключает запись на абонемент; пустой subscriptionId возвращает оплату на мойке.
func (s *Service) UseSubscription(ctx context.Context, a *Actor, appointmentID, subscriptionID string) (domain.Appointment, error) {
	if err := requireRole(a, domain.RoleClient); err != nil {
		return domain.Appointment{}, err
	}
	var result domain.Appointment
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		booking, err := getAppointment(ctx, tx, appointmentID)
		if err != nil {
			return err
		}
		if booking.UserID != a.User.ID {
			return domain.NotFound("Запись не найдена")
		}
		wash, err := getWash(ctx, tx, booking.WashID)
		if err != nil {
			return err
		}
		if err := db.Lock(ctx, tx, ownerKey(wash.OwnerID)); err != nil {
			return err
		}
		if err := cancelStale(ctx, tx, now, a.User.ID, ""); err != nil {
			return err
		}
		if booking, err = getAppointment(ctx, tx, appointmentID); err != nil {
			return err
		}
		if booking.Status != domain.StatusExpected {
			return domain.Invalid("Изменить оплату можно только у ожидающей записи")
		}
		result = *booking
		if subscriptionID == "" {
			result.SubscriptionID, result.BonusSpend = nil, 0
			_, err := tx.Exec(ctx, `update appointments set subscription_id = null, bonus_spend = 0 where id = $1`, appointmentID)
			return err
		}
		sub, err := db.One[domain.Subscription](ctx, tx, `select `+subscriptionCols+` from subscriptions where id = $1 and user_id = $2 and owner_id = $3`,
			subscriptionID, a.User.ID, wash.OwnerID)
		if err != nil {
			return err
		}
		if sub == nil || sub.ExpiresAt <= now || booking.StartAt >= sub.ExpiresAt {
			return domain.Invalid("Абонемент не подходит для этой мойки или истёк")
		}
		var baseService bool
		if len(booking.ServiceIDs) == 1 {
			if err := tx.QueryRow(ctx, `select exists(select 1 from services where id = $1 and not extra)`, booking.ServiceIDs[0]).Scan(&baseService); err != nil {
				return err
			}
		}
		if !baseService || booking.Total > sub.MaxVisitTotal {
			return domain.Invalid(fmt.Sprintf("Абонемент покрывает одну основную услугу до %d ₽ без дополнительных", sub.MaxVisitTotal))
		}
		var reservations int
		if err := tx.QueryRow(ctx, `select count(*)::int from appointments where subscription_id = $1 and status = 'EXPECTED'
			and start_at >= $2 and id <> $3`, subscriptionID, domain.StartOfDay(now), appointmentID).Scan(&reservations); err != nil {
			return err
		}
		if sub.RemainingVisits <= reservations {
			return domain.Invalid("Все оставшиеся мойки уже зарезервированы")
		}
		result.SubscriptionID, result.BonusSpend = &subscriptionID, 0
		_, err = tx.Exec(ctx, `update appointments set subscription_id = $2, bonus_spend = 0 where id = $1`, appointmentID, subscriptionID)
		return err
	})
	return result, err
}
