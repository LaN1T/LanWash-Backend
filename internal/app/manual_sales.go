package app

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

type ActivateSubscriptionInput struct {
	ClientID       string                `json:"clientId"`
	PlanID         string                `json:"planId"`
	RequestID      string                `json:"requestId"`
	PaymentChannel domain.PaymentChannel `json:"paymentChannel"`
}

func (s *Service) ActivateSubscription(ctx context.Context, a *Actor, in ActivateSubscriptionInput) (domain.Subscription, error) {
	if err := requireRole(a, domain.RoleEmployee); err != nil {
		return domain.Subscription{}, err
	}
	if a.User.WashID == nil {
		return domain.Subscription{}, domain.Forbidden("Сотрудник не привязан к мойке")
	}
	switch in.PaymentChannel {
	case domain.ChannelCashier, domain.ChannelCash, domain.ChannelCashierCard:
	default:
		return domain.Subscription{}, domain.Invalid("Выберите канал оплаты на кассе")
	}
	if !strings.HasPrefix(in.RequestID, "subscription-") || len(in.RequestID) > 60 {
		return domain.Subscription{}, domain.Invalid("Некорректный идентификатор продажи")
	}
	washID := *a.User.WashID
	var result domain.Subscription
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
		existing, err := db.One[domain.Subscription](ctx, tx, `select `+subscriptionCols+` from subscriptions where id = $1`, in.RequestID)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.UserID != in.ClientID || existing.PlanID == nil || *existing.PlanID != in.PlanID {
				return domain.Conflict("Идентификатор продажи уже использован")
			}
			result = *existing
			return nil
		}
		client, err := db.One[domain.User](ctx, tx, `select `+userCols+` from users where id = $1 and role = 'CLIENT'`, in.ClientID)
		if err != nil {
			return err
		}
		if client == nil {
			return domain.NotFound("Клиент не найден. Попросите показать личный QR из приложения LanWash")
		}
		plan, err := db.One[domain.SubscriptionPlan](ctx, tx, `select `+planCols+` from subscription_plans where id = $1 and owner_id = $2 and active`, in.PlanID, wash.OwnerID)
		if err != nil {
			return err
		}
		if plan == nil {
			return domain.Invalid("Абонемент в этой сети пока не продаётся")
		}
		result = domain.Subscription{ID: in.RequestID, UserID: client.ID, OwnerID: wash.OwnerID, Title: plan.Title,
			RemainingVisits: plan.Visits, ExpiresAt: now + int64(plan.ValidityDays)*domain.DayMillis, PlanID: &plan.ID,
			TotalVisits: plan.Visits, MaxVisitTotal: plan.MaxVisitTotal}
		if _, err := tx.Exec(ctx, `insert into subscriptions (id, user_id, owner_id, title, remaining_visits, expires_at, created_at,
			plan_id, total_visits, max_visit_total) values ($1, $2, $3, $4, $5, $6, $7, $8, $5, $9)`, result.ID, result.UserID,
			result.OwnerID, result.Title, result.RemainingVisits, result.ExpiresAt, now, result.PlanID, result.MaxVisitTotal); err != nil {
			return err
		}
		actorID := a.User.ID
		return insertOperations(ctx, tx, []domain.WalletOperation{{ID: "payment:" + result.ID, UserID: client.ID, OwnerID: wash.OwnerID,
			Type: domain.OpPayment, Amount: plan.Price, CreatedAt: now, Description: "Покупка абонемента · " + plan.Title,
			SourceID: result.ID, WashID: &washID, ActorUserID: &actorID, PaymentChannel: in.PaymentChannel}})
	})
	return result, err
}

type ActivateNetworkInput struct {
	Name string `json:"name"`
}

func (s *Service) ActivateNetwork(ctx context.Context, a *Actor, in ActivateNetworkInput) (domain.WashNetwork, error) {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return domain.WashNetwork{}, err
	}
	name := domain.Trim(in.Name)
	if domain.Len(name) < 2 || domain.Len(name) > 60 {
		return domain.WashNetwork{}, domain.Invalid("Введите название сети от 2 до 60 символов")
	}
	ownerID := a.User.Owner()
	var result domain.WashNetwork
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := db.Lock(ctx, tx, ownerKey(ownerID)); err != nil {
			return err
		}
		var count int
		var active bool
		if err := tx.QueryRow(ctx, `select (select count(*)::int from washes where owner_id = $1 and published),
			exists(select 1 from networks where owner_id = $1 and active)`, ownerID).Scan(&count, &active); err != nil {
			return err
		}
		if active {
			return domain.Invalid("Сеть уже активна")
		}
		if count < 2 {
			return domain.Invalid("Для сети нужны хотя бы две мойки")
		}
		result = domain.WashNetwork{ID: auth.RandomID("network"), OwnerID: ownerID, Name: name, WashCount: count, CreatedAt: now, Active: true}
		_, err := tx.Exec(ctx, `insert into networks (id, owner_id, name, price, wash_count, created_at, active) values ($1, $2, $3, 0, $4, $5, true)`,
			result.ID, result.OwnerID, result.Name, result.WashCount, result.CreatedAt)
		return err
	})
	return result, err
}
