package domain

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
)

// Порт BookingAvailability.kt, VisitAccounting.kt и AppointmentSelection.kt.

// AvailablePost возвращает первый свободный онлайн-пост или 0. Один пост остаётся для живой очереди, если мойка имеет несколько постов.
func AvailablePost(wash Wash, appointments []Appointment, startAt int64, durationMinutes int) int {
	endAt := startAt + int64(durationMinutes)*60_000
	onlinePosts := max(1, wash.Posts-1)
	for post := 1; post <= onlinePosts; post++ {
		busy := false
		for _, a := range appointments {
			if a.WashID == wash.ID && a.Post == post && a.Status != StatusCancelled && startAt < a.EndAt() && a.StartAt < endAt {
				busy = true
				break
			}
		}
		if !busy {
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

var washHoursPattern = regexp.MustCompile(`^(\d{1,2}):(\d{2})\s*[–-]\s*(\d{1,2}):(\d{2})$`)

func workingWindow(hours string, dayMs int64) (int64, int64) {
	openAt, closesAt := AtHour(dayMs, 8), AtHour(dayMs, 22)
	match := washHoursPattern.FindStringSubmatch(hours)
	if match == nil {
		return openAt, closesAt
	}
	openHour, _ := strconv.Atoi(match[1])
	openMinute, _ := strconv.Atoi(match[2])
	closeHour, _ := strconv.Atoi(match[3])
	closeMinute, _ := strconv.Atoi(match[4])
	if openHour > 23 || closeHour > 23 || openMinute > 59 || closeMinute > 59 {
		return openAt, closesAt
	}
	openAt += int64(openHour*60+openMinute-8*60) * 60_000
	closesAt += int64(closeHour*60+closeMinute-22*60) * 60_000
	if closesAt <= openAt {
		return AtHour(dayMs, 8), AtHour(dayMs, 22)
	}
	return openAt, closesAt
}

// AvailableSlots — 15-минутные слоты в часы работы мойки; визит должен закончиться не позже закрытия.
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
	openAt, closesAt := workingWindow(wash.Hours, dayMs)
	var slots []int64
	for start := openAt; start < closesAt; start += 15 * 60_000 {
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
