package app

import (
	"context"

	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

// Page — страница истории: элементы новые сверху и курсор для следующей страницы (nil — история кончилась).
type Page[T any] struct {
	Items []T    `json:"items"`
	Next  *int64 `json:"next"`
}

const (
	defaultHistoryPage = 50
	maxHistoryPage     = 200
)

func pageSize(limit int) int {
	switch {
	case limit <= 0:
		return defaultHistoryPage
	case limit > maxHistoryPage:
		return maxHistoryPage
	}
	return limit
}

// historyScope — чью историю видит роль: клиент — свою, владелец — своей сети, сотрудник — своей мойки.
func historyScope(a *Actor, operations bool) (column string, value string, err error) {
	if a == nil {
		return "", "", domain.ErrSignIn
	}
	switch a.User.Role {
	case domain.RoleClient:
		return "user_id", a.User.ID, nil
	case domain.RoleOwner:
		if operations {
			return "owner_id", a.User.Owner(), nil
		}
		return "owner", a.User.Owner(), nil
	case domain.RoleEmployee:
		if !operations && a.User.WashID != nil {
			return "wash_id", *a.User.WashID, nil
		}
	}
	return "", "", domain.ErrWrongRole
}

// OperationsHistory — операции кошелька старше before. Строки с тем же временем, что и последняя на странице,
// добавляются целиком, чтобы следующая страница (created_at < next) ничего не пропустила.
func (s *Service) OperationsHistory(ctx context.Context, a *Actor, before int64, limit int) (Page[domain.WalletOperation], error) {
	column, value, err := historyScope(a, true)
	if err != nil {
		return Page[domain.WalletOperation]{}, err
	}
	if before <= 0 {
		before = s.Now() + 1
	}
	n := pageSize(limit)
	where := ` from wallet_operations where ` + column + ` = $1`
	items, err := db.All[domain.WalletOperation](ctx, s.pool, `select `+operationCols+where+` and created_at < $2
		order by created_at desc, id desc limit $3`, value, before, n)
	if err != nil || len(items) < n {
		return Page[domain.WalletOperation]{Items: items}, err
	}
	last := items[len(items)-1]
	seen := make([]string, 0, len(items))
	for _, it := range items {
		seen = append(seen, it.ID)
	}
	rest, err := db.All[domain.WalletOperation](ctx, s.pool, `select `+operationCols+where+` and created_at = $2 and id <> all($3)
		order by id desc`, value, last.CreatedAt, seen)
	if err != nil {
		return Page[domain.WalletOperation]{}, err
	}
	next := last.CreatedAt
	return Page[domain.WalletOperation]{Items: append(items, rest...), Next: &next}, nil
}

// AppointmentsHistory — записи с началом раньше before, по тем же правилам, что и OperationsHistory.
func (s *Service) AppointmentsHistory(ctx context.Context, a *Actor, before int64, limit int) (Page[domain.Appointment], error) {
	column, value, err := historyScope(a, false)
	if err != nil {
		return Page[domain.Appointment]{}, err
	}
	if before <= 0 {
		before = s.Now() + 366*domain.DayMillis
	}
	n := pageSize(limit)
	where := ` from appointments a where a.` + column + ` = $1`
	if column == "owner" {
		where = ` from appointments a where a.wash_id in (select id from washes where owner_id = $1)`
	}
	items, err := db.All[domain.Appointment](ctx, s.pool, `select `+appointmentCols+where+` and a.start_at < $2
		order by a.start_at desc, a.id desc limit $3`, value, before, n)
	if err != nil || len(items) < n {
		return Page[domain.Appointment]{Items: items}, err
	}
	last := items[len(items)-1]
	seen := make([]string, 0, len(items))
	for _, it := range items {
		seen = append(seen, it.ID)
	}
	rest, err := db.All[domain.Appointment](ctx, s.pool, `select `+appointmentCols+where+` and a.start_at = $2 and a.id <> all($3)
		order by a.id desc`, value, last.StartAt, seen)
	if err != nil {
		return Page[domain.Appointment]{}, err
	}
	next := last.StartAt
	return Page[domain.Appointment]{Items: append(items, rest...), Next: &next}, nil
}
