package app

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

// Пределы заявок по чекам: поток ожидающих чеков раздувал бы снимок кассиров мойки.
const (
	maxPendingReceipts = 3
	maxReceiptsPerDay  = 10
)

func (s *Service) SubmitReceipt(ctx context.Context, a *Actor, washID string, amount int, photoMediaID *string) (domain.ReceiptClaim, error) {
	if err := requireRole(a, domain.RoleClient); err != nil {
		return domain.ReceiptClaim{}, err
	}
	claim := domain.ReceiptClaim{ID: auth.RandomID("receipt"), UserID: a.User.ID, WashID: washID, Amount: amount}
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		wash, err := getWash(ctx, tx, washID)
		if err != nil {
			return err
		}
		if !wash.Published || amount < 1 || amount > 100_000 {
			return domain.Invalid("Выберите мойку и укажите сумму до 100 000 ₽")
		}
		if err := db.Lock(ctx, tx, userKey(a.User.ID)); err != nil {
			return err
		}
		var pendingHere, today int
		if err := tx.QueryRow(ctx, `select count(*) filter (where wash_id = $2 and approved is null)::int,
			count(*) filter (where created_at >= $3)::int from receipt_claims where user_id = $1`,
			a.User.ID, washID, now-domain.DayMillis).Scan(&pendingHere, &today); err != nil {
			return err
		}
		if pendingHere >= maxPendingReceipts {
			return domain.Invalid("Чеки этой мойки уже ждут проверки. Дождитесь решения кассира")
		}
		if today >= maxReceiptsPerDay {
			return domain.Invalid("За сутки отправлено слишком много чеков. Попробуйте завтра")
		}
		if photoMediaID != nil {
			if err := attachMedia(ctx, tx, a, *photoMediaID, "receipt"); err != nil {
				return domain.Invalid("Фотография недоступна. Выберите её ещё раз")
			}
			claim.PhotoPath = strPtr("media:" + *photoMediaID)
		}
		claim.CreatedAt = now
		_, err = tx.Exec(ctx, `insert into receipt_claims (id, user_id, wash_id, amount, created_at, photo_media) values ($1, $2, $3, $4, $5, $6)`,
			claim.ID, claim.UserID, claim.WashID, claim.Amount, now, photoMediaID)
		return err
	})
	return claim, err
}

func (s *Service) DecideReceipt(ctx context.Context, a *Actor, id string, approve bool) error {
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		claim, err := db.One[domain.ReceiptClaim](ctx, tx, `select `+receiptCols+` from receipt_claims where id = $1`, id)
		if err != nil {
			return err
		}
		if claim == nil {
			return domain.NotFound("Заявка по чеку не найдена")
		}
		if err := requireCashier(ctx, tx, a, claim.WashID); err != nil {
			return err
		}
		// Сотрудник не начисляет бонусы самому себе: свой чек (тот же телефон) проверяет другой сотрудник мойки.
		if approve && a.User.Role == domain.RoleEmployee {
			var own bool
			if err := tx.QueryRow(ctx, `select phone = $2 from users where id = $1`, claim.UserID, a.User.Phone).Scan(&own); err != nil {
				return err
			}
			if own {
				return domain.Forbidden("Свой чек одобрить нельзя: его проверит другой сотрудник")
			}
		}
		wash, err := getWash(ctx, tx, claim.WashID)
		if err != nil {
			return err
		}
		if err := db.Lock(ctx, tx, ownerKey(wash.OwnerID)); err != nil {
			return err
		}
		var decided bool
		if err := tx.QueryRow(ctx, `select approved is not null from receipt_claims where id = $1`, id).Scan(&decided); err != nil {
			return err
		}
		if decided {
			return nil
		}
		earned := 0
		if approve {
			rules, err := rulesFor(ctx, tx, wash.OwnerID)
			if err != nil {
				return err
			}
			lots, _, err := availableBalance(ctx, tx, claim.UserID, wash.OwnerID, "", now)
			if err != nil {
				return err
			}
			actorID := a.User.ID
			source := "receipt:" + claim.ID
			if err := settle(ctx, tx, lots, domain.SettleInput{UserID: claim.UserID, OwnerID: wash.OwnerID, WashID: wash.ID,
				SourceID: source, Total: claim.Amount, Now: now, Description: "Оплата по чеку · " + wash.Name, Rules: rules,
				ActorUserID: &actorID, Channel: domain.ChannelReceipt}); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `select coalesce((select amount from wallet_operations where id = $1), 0)`, "cashback:"+source).Scan(&earned); err != nil {
				return err
			}
		}
		var approvedAt *int64
		if approve {
			approvedAt = &now
		}
		_, err = tx.Exec(ctx, `update receipt_claims set approved = $2, approved_at = $3, cashback = $4 where id = $1`, id, approve, approvedAt, earned)
		return err
	})
}
