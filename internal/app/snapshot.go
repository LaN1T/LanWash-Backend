package app

import (
	"context"
	"fmt"

	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

// Snapshot собирает данные, которые нужны экранам роли, и только их.
func (s *Service) Snapshot(ctx context.Context, a *Actor) (domain.Snapshot, error) {
	now := s.Now()
	snap := domain.Snapshot{
		Users: []domain.User{a.User}, Washes: []domain.Wash{}, Services: []domain.Service{}, Cars: []domain.Car{},
		Appointments: []domain.Appointment{}, BonusLots: []domain.BonusLot{}, Operations: []domain.WalletOperation{},
		Rules: []domain.LoyaltyRules{}, WashApplications: []domain.WashApplication{}, Complaints: []domain.Complaint{},
		Employees: []domain.Employee{}, ReceiptClaims: []domain.ReceiptClaim{}, Subscriptions: []domain.Subscription{},
		Networks: []domain.WashNetwork{}, Reviews: []domain.Review{}, Plans: []domain.SubscriptionPlan{}, CurrentUserID: &a.User.ID,
	}
	var err error
	switch a.User.Role {
	case domain.RoleClient:
		err = s.clientSnapshot(ctx, a, &snap, now)
	case domain.RoleEmployee:
		err = s.employeeSnapshot(ctx, a, &snap, now)
	case domain.RoleOwner:
		err = s.ownerSnapshot(ctx, a, &snap)
	case domain.RoleAdmin:
		err = s.adminSnapshot(ctx, &snap, now)
	}
	if err != nil {
		return domain.Snapshot{}, err
	}
	for i := range snap.Washes {
		snap.Washes[i].FreePosts = domain.FreePosts(snap.Washes[i], snap.Appointments, now)
	}
	return snap, nil
}

// load выполняет запрос и кладёт результат в dst.
func load[T any](ctx context.Context, q db.Q, dst *[]T, query string, args ...any) error {
	items, err := db.All[T](ctx, q, query, args...)
	if err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	*dst = items
	return nil
}

// История в снимке ограничена: ожидающие записи — все, остальное — за год и не больше лимита строк.
// Более старое отдают /v1/history/... постранично.
const (
	historyWindow      = 365 * domain.DayMillis
	clientHistoryLimit = 1000
	ownerHistoryLimit  = 5000
)

func (s *Service) clientSnapshot(ctx context.Context, a *Actor, snap *domain.Snapshot, now int64) error {
	uid := a.User.ID
	since := now - historyWindow
	steps := []func() error{
		func() error {
			return load(ctx, s.pool, &snap.Washes, `select `+washCols+` from washes w where w.published order by w.created_at`)
		},
		func() error {
			return load(ctx, s.pool, &snap.Services, `select `+serviceCols+` from services
				where enabled and wash_id in (select id from washes where published) order by wash_id, position, id`)
		},
		func() error {
			return load(ctx, s.pool, &snap.Rules, `select `+rulesCols+` from loyalty_rules
				where owner_id in (select owner_id from washes where published)`)
		},
		func() error {
			return load(ctx, s.pool, &snap.Networks, `select `+networkCols+` from networks where active`)
		},
		func() error {
			return load(ctx, s.pool, &snap.Plans, `select `+planCols+` from subscription_plans
				where active and owner_id in (select owner_id from washes where published) order by owner_id, price, created_at`)
		},
		func() error {
			return load(ctx, s.pool, &snap.Cars, `select `+carCols+` from cars where user_id = $1 order by created_at`, uid)
		},
		func() error {
			if err := load(ctx, s.pool, &snap.Appointments, `select `+appointmentCols+` from appointments a where a.user_id = $1
				and (a.status = 'EXPECTED' or a.start_at >= $2) order by a.start_at desc limit $3`, uid, since, clientHistoryLimit); err != nil {
				return err
			}
			// Занятость постов чужими записями — без данных о клиентах, чтобы слоты считались на телефоне.
			var busy []domain.Appointment
			if err := load(ctx, s.pool, &busy, `select 'busy-' || md5(a.id) as id, '' as user_id, a.wash_id, '' as car_id,
				'{}'::text[] as service_ids, a.start_at, a.duration_minutes, 0 as total, 0 as bonus_spend, 0 as cashback, a.status, a.post,
				'[]'::jsonb as service_quotes, '' as car_title, '' as car_plate, '' as car_region, a.arrived_at
				from appointments a where a.user_id <> $1 and a.status = 'EXPECTED' and a.start_at >= $2`, uid, domain.StartOfDay(now)); err != nil {
				return err
			}
			for i := range busy {
				busy[i].ServiceIDs, busy[i].ServiceQuotes = []string{}, []domain.BookedService{}
			}
			snap.Appointments = append(snap.Appointments, busy...)
			return nil
		},
		func() error {
			// Израсходованные и давно сгоревшие партии бонусов на баланс не влияют.
			return load(ctx, s.pool, &snap.BonusLots, `select `+lotCols+` from bonus_lots where user_id = $1
				and (remaining > 0 or expires_at >= $2)`, uid, since)
		},
		func() error {
			return load(ctx, s.pool, &snap.Operations, `select `+operationCols+` from wallet_operations where user_id = $1
				and created_at >= $2 order by created_at desc limit $3`, uid, since, clientHistoryLimit)
		},
		func() error {
			return load(ctx, s.pool, &snap.ReceiptClaims, `select `+receiptCols+` from receipt_claims where user_id = $1
				and (approved is null or created_at >= $2) order by created_at desc limit $3`, uid, since, clientHistoryLimit)
		},
		func() error {
			return load(ctx, s.pool, &snap.Subscriptions, `select `+subscriptionCols+` from subscriptions where user_id = $1
				and expires_at >= $2 order by created_at desc`, uid, since)
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	// Мойки, где клиент уже был, остаются в истории, даже если их скрыли из каталога.
	return s.addHistoryWashes(ctx, snap)
}

func (s *Service) addHistoryWashes(ctx context.Context, snap *domain.Snapshot) error {
	known := map[string]bool{}
	for _, w := range snap.Washes {
		known[w.ID] = true
	}
	var missing []string
	for _, a := range snap.Appointments {
		if a.UserID != "" && !known[a.WashID] {
			missing, known[a.WashID] = append(missing, a.WashID), true
		}
	}
	for _, r := range snap.ReceiptClaims {
		if !known[r.WashID] {
			missing, known[r.WashID] = append(missing, r.WashID), true
		}
	}
	if len(missing) == 0 {
		return nil
	}
	var extra []domain.Wash
	if err := load(ctx, s.pool, &extra, `select `+washCols+` from washes w where w.id = any($1)`, missing); err != nil {
		return err
	}
	snap.Washes = append(snap.Washes, extra...)
	return nil
}

func (s *Service) employeeSnapshot(ctx context.Context, a *Actor, snap *domain.Snapshot, now int64) error {
	if a.User.WashID == nil || a.User.OwnerID == nil {
		return nil
	}
	washID, ownerID := *a.User.WashID, *a.User.OwnerID
	today := domain.StartOfDay(now)
	steps := []func() error{
		func() error {
			return load(ctx, s.pool, &snap.Employees, `select `+employeeCols+` from employees where id = $1`, a.User.ID)
		},
		// Все мойки сети нужны, чтобы пересчитать резерв бонусов клиента (paymentQuote).
		func() error {
			return load(ctx, s.pool, &snap.Washes, `select `+washCols+` from washes w where w.owner_id = $1 order by w.created_at`, ownerID)
		},
		func() error {
			return load(ctx, s.pool, &snap.Services, `select `+serviceCols+` from services where wash_id = $1 order by position, id`, washID)
		},
		func() error {
			return load(ctx, s.pool, &snap.Rules, `select `+rulesCols+` from loyalty_rules where owner_id = $1`, ownerID)
		},
		func() error {
			// Записи своей мойки с сегодняшнего дня и активные записи тех же клиентов в других мойках сети (только для расчёта бонусов).
			return load(ctx, s.pool, &snap.Appointments, `select `+appointmentCols+` from appointments a
				where (a.wash_id = $1 and a.start_at >= $2)
				or (a.status = 'EXPECTED' and a.start_at >= $2 and a.wash_id in (select id from washes where owner_id = $3)
					and a.user_id in (select user_id from appointments where wash_id = $1 and start_at >= $2))
				order by a.start_at`, washID, today, ownerID)
		},
		func() error {
			return load(ctx, s.pool, &snap.ReceiptClaims, `select `+receiptCols+` from receipt_claims where wash_id = $1
				and (approved is null or created_at >= $2) order by created_at desc`, washID, now-30*domain.DayMillis)
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	clients := map[string]bool{}
	var ids, carIDs []string
	for _, appt := range snap.Appointments {
		if !clients[appt.UserID] {
			clients[appt.UserID] = true
			ids = append(ids, appt.UserID)
		}
		if appt.WashID == washID {
			carIDs = append(carIDs, appt.CarID)
		}
	}
	for _, claim := range snap.ReceiptClaims {
		if !clients[claim.UserID] {
			clients[claim.UserID] = true
			ids = append(ids, claim.UserID)
		}
	}
	more := []func() error{
		func() error {
			var users []domain.User
			if err := load(ctx, s.pool, &users, `select `+userCols+` from users where id = any($1) and role = 'CLIENT'`, ids); err != nil {
				return err
			}
			snap.Users = append(snap.Users, users...)
			return nil
		},
		func() error {
			return load(ctx, s.pool, &snap.Cars, `select `+carCols+` from cars where id = any($1)`, carIDs)
		},
		func() error {
			return load(ctx, s.pool, &snap.BonusLots, `select `+lotCols+` from bonus_lots where owner_id = $1 and user_id = any($2)`, ownerID, ids)
		},
		func() error {
			return load(ctx, s.pool, &snap.Subscriptions, `select `+subscriptionCols+` from subscriptions where owner_id = $1 and user_id = any($2)`,
				ownerID, ids)
		},
	}
	for _, step := range more {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) ownerSnapshot(ctx context.Context, a *Actor, snap *domain.Snapshot) error {
	ownerID := a.User.Owner()
	since := s.Now() - historyWindow
	steps := []func() error{
		func() error {
			return load(ctx, s.pool, &snap.Washes, `select `+washCols+` from washes w where w.owner_id = $1 order by w.created_at`, ownerID)
		},
		func() error {
			return load(ctx, s.pool, &snap.Services, `select `+serviceCols+` from services
				where wash_id in (select id from washes where owner_id = $1) order by wash_id, position, id`, ownerID)
		},
		func() error {
			return load(ctx, s.pool, &snap.Appointments, `select `+appointmentCols+` from appointments a
				where a.wash_id in (select id from washes where owner_id = $1) and (a.status = 'EXPECTED' or a.start_at >= $2)
				order by a.start_at desc limit $3`, ownerID, since, ownerHistoryLimit)
		},
		func() error {
			return load(ctx, s.pool, &snap.BonusLots, `select `+lotCols+` from bonus_lots where owner_id = $1
				and (remaining > 0 or expires_at >= $2)`, ownerID, since)
		},
		func() error {
			return load(ctx, s.pool, &snap.Operations, `select `+operationCols+` from wallet_operations where owner_id = $1
				and created_at >= $2 order by created_at desc limit $3`, ownerID, since, ownerHistoryLimit)
		},
		func() error {
			return load(ctx, s.pool, &snap.Rules, `select `+rulesCols+` from loyalty_rules where owner_id = $1`, ownerID)
		},
		func() error {
			if err := load(ctx, s.pool, &snap.Employees, `select `+employeeCols+`, temporary_password from employees
				where owner_id = $1 order by name`, ownerID); err != nil {
				return err
			}
			for i := range snap.Employees {
				snap.Employees[i].TemporaryPassword = s.box.Open(snap.Employees[i].TemporaryPassword)
			}
			return nil
		},
		func() error {
			return load(ctx, s.pool, &snap.Plans, `select `+planCols+` from subscription_plans where owner_id = $1 order by created_at, id`, ownerID)
		},
		func() error {
			return load(ctx, s.pool, &snap.ReceiptClaims, `select `+receiptCols+` from receipt_claims
				where wash_id in (select id from washes where owner_id = $1) and (approved is null or created_at >= $2)
				order by created_at desc limit $3`, ownerID, since, ownerHistoryLimit)
		},
		func() error {
			return load(ctx, s.pool, &snap.Networks, `select `+networkCols+` from networks where owner_id = $1`, ownerID)
		},
		func() error {
			return load(ctx, s.pool, &snap.Subscriptions, `select `+subscriptionCols+` from subscriptions where owner_id = $1
				and expires_at >= $2`, ownerID, since)
		},
		func() error {
			if err := load(ctx, s.pool, &snap.WashApplications, `select `+applicationCols+` from wash_applications
				where existing_owner_id = $1 order by created_at desc`, ownerID); err != nil {
				return err
			}
			snap.WashApplications = publicApplications(snap.WashApplications, s.Now())
			return nil
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	// Клиенты и сотрудники — для имён в истории: только те, кто есть в загруженной (ограниченной) истории.
	ids := map[string]bool{}
	for _, x := range snap.Appointments {
		ids[x.UserID] = true
	}
	for _, x := range snap.Operations {
		ids[x.UserID] = true
	}
	for _, x := range snap.ReceiptClaims {
		ids[x.UserID] = true
	}
	for _, x := range snap.Employees {
		ids[x.ID] = true
	}
	delete(ids, a.User.ID)
	list := make([]string, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	var users []domain.User
	if err := load(ctx, s.pool, &users, `select `+userCols+` from users where id = any($1)`, list); err != nil {
		return err
	}
	snap.Users = append(snap.Users, users...)
	if len(snap.Rules) == 0 {
		snap.Rules = []domain.LoyaltyRules{domain.DefaultRules(ownerID)}
	}
	return nil
}

func (s *Service) adminSnapshot(ctx context.Context, snap *domain.Snapshot, now int64) error {
	steps := []func() error{
		func() error {
			return load(ctx, s.pool, &snap.Washes, `select `+washCols+` from washes w order by w.created_at`)
		},
		func() error {
			if err := load(ctx, s.pool, &snap.WashApplications, `select `+applicationCols+` from wash_applications
				where status = 'PENDING' or created_at >= $1 order by created_at desc limit $2`, now-historyWindow, ownerHistoryLimit); err != nil {
				return err
			}
			snap.WashApplications = publicApplications(snap.WashApplications, s.Now())
			return nil
		},
		func() error {
			return load(ctx, s.pool, &snap.Complaints, `select `+complaintCols+` from complaints
				where not resolved or created_at >= $1 order by created_at desc limit $2`, now-historyWindow, ownerHistoryLimit)
		},
		func() error {
			// Для счётчика предстоящих записей перед скрытием мойки достаточно обезличенных записей.
			if err := load(ctx, s.pool, &snap.Appointments, `select a.id, '' as user_id, a.wash_id, '' as car_id, '{}'::text[] as service_ids,
				a.start_at, a.duration_minutes, 0 as total, 0 as bonus_spend, 0 as cashback, a.status, a.post, '[]'::jsonb as service_quotes,
				'' as car_title, '' as car_plate, '' as car_region from appointments a where a.status = 'EXPECTED' and a.start_at >= $1`,
				domain.StartOfDay(now)); err != nil {
				return err
			}
			for i := range snap.Appointments {
				snap.Appointments[i].ServiceIDs, snap.Appointments[i].ServiceQuotes = []string{}, []domain.BookedService{}
			}
			return nil
		},
		func() error {
			var owners []domain.User
			if err := load(ctx, s.pool, &owners, `select `+userCols+` from users where role = 'OWNER'`); err != nil {
				return err
			}
			snap.Users = append(snap.Users, owners...)
			return nil
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}
