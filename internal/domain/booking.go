package domain

import (
	"cmp"
	"slices"
)

// Порт BookingAvailability.kt, VisitAccounting.kt и AppointmentSelection.kt.

// PostAvailable проверяет конкретный пост на всём интервале записи.
func PostAvailable(wash Wash, appointments []Appointment, post int, startAt int64, durationMinutes int) bool {
	if post < 1 || post > wash.Posts {
		return false
	}
	endAt := startAt + int64(durationMinutes)*60_000
	for _, a := range appointments {
		if a.WashID == wash.ID && a.Post == post && a.Status != StatusCancelled && startAt < a.EndAt() && a.StartAt < endAt {
			return false
		}
	}
	return true
}

// AvailablePost возвращает первый свободный пост на интервал или 0, если все заняты.
func AvailablePost(wash Wash, appointments []Appointment, startAt int64, durationMinutes int) int {
	for post := 1; post <= wash.Posts; post++ {
		if PostAvailable(wash, appointments, post, startAt, durationMinutes) {
			return post
		}
	}
	return 0
}

// SelectServices проверяет выбор услуг: ровно одна основная, все включены и принадлежат мойке.
func SelectServices(services []Service, washID string, serviceIDs []string) ([]Service, bool) {
	unique := map[string]bool{}
	for _, id := range serviceIDs {
		unique[id] = true
	}
	var selected []Service
	base := 0
	for _, s := range services {
		if unique[s.ID] && s.WashID == washID && s.Enabled {
			selected = append(selected, s)
			if !s.Extra {
				base++
			}
		}
	}
	return selected, base == 1 && len(selected) == len(unique)
}

// BookingHorizonDays — на сколько дней вперёд сервер принимает запись. Приложения показывают 7 дней, запас — для
// клиентов, у которых часы спешат или отстают, и для будущих версий; без предела можно занять все посты на годы вперёд.
const BookingHorizonDays = 14

// MaxUpcomingBookings — сколько предстоящих записей может быть у клиента одновременно.
const MaxUpcomingBookings = 10

// AvailableSlots — начала 15-минутных слотов с 8:00 в день dayMs, где выбранные услуги помещаются до 22:00.
func AvailableSlots(wash Wash, services []Service, appointments []Appointment, dayMs int64, serviceIDs []string, now int64) []int64 {
	if !wash.Published || !wash.Open {
		return nil
	}
	selected, ok := SelectServices(services, wash.ID, serviceIDs)
	if !ok {
		return nil
	}
	duration := 0
	for _, s := range selected {
		duration += s.DurationMinutes
	}
	closesAt := AtHour(dayMs, 22)
	var slots []int64
	for quarter := 0; quarter < (22-8)*4; quarter++ {
		start := AtHour(dayMs, 8) + int64(quarter)*15*60_000
		if start > now && start+int64(duration)*60_000 <= closesAt && AvailablePost(wash, appointments, start, duration) != 0 {
			slots = append(slots, start)
		}
	}
	return slots
}

// IsReservationActive: ожидающая запись на сегодня или позже держит пост и бонусы.
func IsReservationActive(a Appointment, now int64) bool {
	return a.Status == StatusExpected && DateKey(a.StartAt) >= DateKey(now)
}

// IsExpectedToday — кассир подтверждает только ожидающие записи на сегодня.
func IsExpectedToday(a Appointment, now int64) bool {
	return a.Status == StatusExpected && DateKey(a.StartAt) == DateKey(now)
}

// FreePosts — сколько постов мойки свободно прямо сейчас: пост занят по расписанию записи
// или машиной, которая заехала в бокс и ещё не оплатила визит.
func FreePosts(wash Wash, appointments []Appointment, now int64) int {
	free := 0
	for post := 1; post <= wash.Posts; post++ {
		busy := false
		for _, a := range appointments {
			if a.WashID == wash.ID && a.Post == post && a.Status == StatusExpected && (a.ArrivedAt != nil || now >= a.StartAt && now < a.EndAt()) {
				busy = true
				break
			}
		}
		if !busy {
			free++
		}
	}
	return free
}

type PaymentQuote struct {
	MoneyPaid      int     `json:"moneyPaid"`
	BonusSpend     int     `json:"bonusSpend"`
	Cashback       int     `json:"cashback"`
	Subscription   bool    `json:"subscription"`
	SubscriptionID *string `json:"subscriptionId"`
}

// Quote пересчитывает оплату перед подтверждением: бронь не продлевает срок бонусов.
// otherReservations — бонусы, зарезервированные другими активными записями клиента в этой сети.
func Quote(a Appointment, rules LoyaltyRules, lots []BonusLot, otherReservations int, now int64) (PaymentQuote, error) {
	if a.SubscriptionID != nil {
		return PaymentQuote{Subscription: true, SubscriptionID: a.SubscriptionID}, nil
	}
	available := max(WalletBalance(lots, a.UserID, rules.OwnerID, now)-otherReservations, 0)
	limit, err := MaxSpend(a.Total, available, rules)
	if err != nil {
		return PaymentQuote{}, err
	}
	spend := min(a.BonusSpend, limit)
	cashback, err := Cashback(a.Total, spend, rules)
	if err != nil {
		return PaymentQuote{}, err
	}
	return PaymentQuote{MoneyPaid: a.Total - spend, BonusSpend: spend, Cashback: cashback}, nil
}

func (q PaymentQuote) Equal(o PaymentQuote) bool {
	same := (q.SubscriptionID == nil) == (o.SubscriptionID == nil) &&
		(q.SubscriptionID == nil || *q.SubscriptionID == *o.SubscriptionID)
	return same && q.MoneyPaid == o.MoneyPaid && q.BonusSpend == o.BonusSpend && q.Cashback == o.Cashback && q.Subscription == o.Subscription
}

// NearestToday — ближайшая к текущему моменту ожидающая запись на сегодня (для сканера QR).
func NearestToday(appointments []Appointment, washID, userID string, now int64) *Appointment {
	today := DateKey(now)
	var found []Appointment
	for _, a := range appointments {
		if a.WashID == washID && (userID == "" || a.UserID == userID) && a.Status == StatusExpected && DateKey(a.StartAt) == today {
			found = append(found, a)
		}
	}
	if len(found) == 0 {
		return nil
	}
	abs := func(v int64) int64 {
		if v < 0 {
			return -v
		}
		return v
	}
	best := slices.MinFunc(found, func(a, b Appointment) int {
		return cmp.Or(cmp.Compare(abs(a.StartAt-now), abs(b.StartAt-now)), cmp.Compare(a.StartAt, b.StartAt), cmp.Compare(a.ID, b.ID))
	})
	return &best
}
