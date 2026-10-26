package domain

import (
	"cmp"
	"slices"
)

// Порт BonusEngine.kt: бонусы начисляются лотами со сроком, списываются в порядке истечения.

func ValidateRules(r LoyaltyRules) error {
	if r.CashbackPercent < 0 || r.CashbackPercent > 50 {
		return Invalid("Кешбэк должен быть от 0 до 50%")
	}
	if r.MaxSpendPercent < 0 || r.MaxSpendPercent > 100 {
		return Invalid("Лимит списания должен быть от 0 до 100%")
	}
	if r.ValidityDays < 1 || r.ValidityDays > 365 {
		return Invalid("Срок действия должен быть от 1 до 365 дней")
	}
	if r.SubscriptionPrice != 0 && (r.SubscriptionPrice < 100 || r.SubscriptionPrice > 100_000) {
		return Invalid("Цена абонемента должна быть от 100 до 100 000 ₽ или 0, если абонемент не продаётся")
	}
	return nil
}

func MaxSpend(total, balance int, r LoyaltyRules) (int, error) {
	if err := ValidateRules(r); err != nil {
		return 0, err
	}
	if total < 0 || balance < 0 {
		return 0, Invalid("Сумма не может быть отрицательной")
	}
	return min(int(int64(total)*int64(r.MaxSpendPercent)/100), balance), nil
}

func Cashback(total, bonusSpend int, r LoyaltyRules) (int, error) {
	if err := ValidateRules(r); err != nil {
		return 0, err
	}
	if total < 0 || bonusSpend < 0 || bonusSpend > total {
		return 0, Invalid("Некорректная сумма оплаты")
	}
	return int((int64(total) - int64(bonusSpend)) * int64(r.CashbackPercent) / 100), nil
}

// WalletBalance — сумма действующих бонусов клиента в сети владельца.
func WalletBalance(lots []BonusLot, userID, ownerID string, now int64) int {
	sum := 0
	for _, lot := range lots {
		if lot.UserID == userID && lot.OwnerID == ownerID && lot.ExpiresAt > now {
			sum += lot.Remaining
		}
	}
	return sum
}

type SettleInput struct {
	UserID      string
	OwnerID     string
	WashID      string
	SourceID    string
	Total       int
	BonusSpend  int
	Now         int64
	Description string
	Rules       LoyaltyRules
	ActorUserID *string
	Channel     PaymentChannel
}

type Settlement struct {
	// Changed — существующие лоты, у которых изменился остаток.
	Changed    []BonusLot
	NewLot     *BonusLot
	Operations []WalletOperation
	Cashback   int
}

// Settle проводит оплату: списывает бонусы, начисляет кешбэк и записывает операции.
// lots — бонусы клиента в сети владельца. Повторная оплата того же sourceId отсекается вызывающим кодом
// по операции "payment:<sourceId>".
func Settle(lots []BonusLot, in SettleInput) (Settlement, error) {
	if in.Rules.OwnerID != in.OwnerID {
		return Settlement{}, Invalid("Правила лояльности относятся к другой сети")
	}
	if in.Total <= 0 {
		return Settlement{}, Invalid("Сумма оплаты должна быть больше нуля")
	}
	balance := WalletBalance(lots, in.UserID, in.OwnerID, in.Now)
	limit, err := MaxSpend(in.Total, balance, in.Rules)
	if err != nil {
		return Settlement{}, err
	}
	if in.BonusSpend < 0 || in.BonusSpend > limit {
		return Settlement{}, Invalid("Недостаточно бонусов или превышен лимит списания")
	}
	active := make([]BonusLot, 0, len(lots))
	for _, lot := range lots {
		if lot.UserID == in.UserID && lot.OwnerID == in.OwnerID && lot.ExpiresAt > in.Now && lot.Remaining > 0 {
			active = append(active, lot)
		}
	}
	slices.SortFunc(active, func(a, b BonusLot) int {
		return cmp.Or(cmp.Compare(a.ExpiresAt, b.ExpiresAt), cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	var out Settlement
	remaining := in.BonusSpend
	for _, lot := range active {
		if remaining == 0 {
			break
		}
		consumed := min(remaining, lot.Remaining)
		remaining -= consumed
		lot.Remaining -= consumed
		out.Changed = append(out.Changed, lot)
	}
	earned, err := Cashback(in.Total, in.BonusSpend, in.Rules)
	if err != nil {
		return Settlement{}, err
	}
	washID := in.WashID
	op := func(prefix string, t OperationType, amount int) WalletOperation {
		return WalletOperation{ID: prefix + ":" + in.SourceID, UserID: in.UserID, OwnerID: in.OwnerID, Type: t,
			Amount: amount, CreatedAt: in.Now, Description: in.Description, SourceID: in.SourceID, WashID: &washID,
			ActorUserID: in.ActorUserID, PaymentChannel: in.Channel}
	}
	out.Operations = append(out.Operations, op("payment", OpPayment, in.Total-in.BonusSpend))
	if in.BonusSpend > 0 {
		out.Operations = append(out.Operations, op("spend", OpSpend, in.BonusSpend))
	}
	if earned > 0 {
		out.Operations = append(out.Operations, op("cashback", OpCashback, earned))
		out.NewLot = &BonusLot{ID: "cashback:" + in.SourceID, UserID: in.UserID, OwnerID: in.OwnerID, Amount: earned,
			Remaining: earned, ExpiresAt: in.Now + int64(in.Rules.ValidityDays)*DayMillis, CreatedAt: in.Now}
	}
	out.Cashback = earned
	return out, nil
}
