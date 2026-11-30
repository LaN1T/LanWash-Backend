package domain

import (
	"slices"
	"testing"
	"time"
)

// Тесты повторяют BonusEngineTest, BookingAvailabilityTest и ValidationTest из Android-приложения.

const now int64 = 1_800_000_000_000

var rules = LoyaltyRules{OwnerID: "network", CashbackPercent: 10, MaxSpendPercent: 30, ValidityDays: 90}

func seedLots() []BonusLot {
	return []BonusLot{
		{ID: "later", UserID: "customer", OwnerID: "network", Amount: 800, Remaining: 800, ExpiresAt: now + 60*DayMillis, CreatedAt: now - 20*DayMillis},
		{ID: "earlier", UserID: "customer", OwnerID: "network", Amount: 200, Remaining: 200, ExpiresAt: now + 5*DayMillis, CreatedAt: now - 85*DayMillis},
		{ID: "other-owner", UserID: "customer", OwnerID: "other-network", Amount: 500, Remaining: 500, ExpiresAt: now + DayMillis, CreatedAt: now},
		{ID: "other-user", UserID: "other-customer", OwnerID: "network", Amount: 600, Remaining: 600, ExpiresAt: now + DayMillis, CreatedAt: now},
	}
}

func settle(t *testing.T, lots []BonusLot, spend int, r LoyaltyRules) Settlement {
	t.Helper()
	s, err := Settle(lots, SettleInput{UserID: "customer", OwnerID: "network", WashID: "wash", SourceID: "booking-1",
		Total: 1000, BonusSpend: spend, Now: now, Description: "Мойка", Rules: r})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func apply(lots []BonusLot, s Settlement) []BonusLot {
	out := slices.Clone(lots)
	for _, c := range s.Changed {
		for i := range out {
			if out[i].ID == c.ID {
				out[i] = c
			}
		}
	}
	if s.NewLot != nil {
		out = append(out, *s.NewLot)
	}
	return out
}

func amountOf(ops []WalletOperation, t OperationType) int {
	for _, op := range ops {
		if op.Type == t {
			return op.Amount
		}
	}
	return -1
}

func TestCashbackOnlyUsesMoneyPortion(t *testing.T) {
	s := settle(t, seedLots(), 300, rules)
	if amountOf(s.Operations, OpCashback) != 70 || amountOf(s.Operations, OpPayment) != 700 || amountOf(s.Operations, OpSpend) != 300 {
		t.Fatalf("operations: %+v", s.Operations)
	}
	if got := WalletBalance(apply(seedLots(), s), "customer", "network", now); got != 770 {
		t.Fatalf("balance = %d", got)
	}
}

func TestLotsAreConsumedByEarliestExpiry(t *testing.T) {
	lots := apply(seedLots(), settle(t, seedLots(), 300, rules))
	for _, lot := range lots {
		if lot.ID == "earlier" && lot.Remaining != 0 || lot.ID == "later" && lot.Remaining != 700 {
			t.Fatalf("lot %s remaining %d", lot.ID, lot.Remaining)
		}
	}
}

func TestOwnerAndUserWalletsStayIsolated(t *testing.T) {
	lots := apply(seedLots(), settle(t, seedLots(), 300, rules))
	if WalletBalance(lots, "customer", "other-network", now) != 500 || WalletBalance(lots, "other-customer", "network", now) != 600 {
		t.Fatal("wallets leaked")
	}
}

func TestSpendLimits(t *testing.T) {
	for _, spend := range []int{301, -1} {
		if _, err := Settle(seedLots(), SettleInput{UserID: "customer", OwnerID: "network", SourceID: "x", Total: 1000,
			BonusSpend: spend, Now: now, Rules: rules}); err == nil {
			t.Fatalf("spend %d accepted", spend)
		}
	}
	var foreign []BonusLot
	for _, lot := range seedLots() {
		if lot.OwnerID != "network" {
			foreign = append(foreign, lot)
		}
	}
	if _, err := Settle(foreign, SettleInput{UserID: "customer", OwnerID: "network", SourceID: "x", Total: 1000,
		BonusSpend: 1, Now: now, Rules: rules}); err == nil {
		t.Fatal("spent another owner's bonuses")
	}
}

func TestExpiredLotsAreNotSpendable(t *testing.T) {
	expired := []BonusLot{{ID: "expired", UserID: "customer", OwnerID: "network", Amount: 500, Remaining: 500, ExpiresAt: now, CreatedAt: now - DayMillis}}
	if WalletBalance(expired, "customer", "network", now) != 0 {
		t.Fatal("expired lot counted")
	}
	s := settle(t, expired, 0, rules)
	if got := WalletBalance(apply(expired, s), "customer", "network", now); got != 100 {
		t.Fatalf("balance = %d", got)
	}
}

func TestNewLotExpiryAndZeroCashback(t *testing.T) {
	s := settle(t, seedLots(), 300, rules)
	if s.NewLot == nil || s.NewLot.ExpiresAt != now+90*DayMillis || s.NewLot.ID != "cashback:booking-1" {
		t.Fatalf("new lot %+v", s.NewLot)
	}
	zero := rules
	zero.CashbackPercent = 0
	s = settle(t, seedLots(), 300, zero)
	if s.NewLot != nil || amountOf(s.Operations, OpCashback) != -1 {
		t.Fatal("empty cashback lot created")
	}
}

func TestMoneyArithmetic(t *testing.T) {
	if v, _ := MaxSpend(599, 10_000, rules); v != 179 {
		t.Fatalf("maxSpend = %d", v)
	}
	if v, _ := Cashback(599, 179, rules); v != 42 {
		t.Fatalf("cashback = %d", v)
	}
	if v, _ := MaxSpend(2_000_000_000, 2_000_000_000, rules); v != 600_000_000 {
		t.Fatalf("overflow: %d", v)
	}
	bad := rules
	bad.MaxSpendPercent = 101
	if ValidateRules(bad) == nil {
		t.Fatal("invalid rules accepted")
	}
}

func TestSubscriptionPriceValidation(t *testing.T) {
	for price, ok := range map[int]bool{0: true, 100: true, 100_000: true, 99: false, 100_001: false, -1: false} {
		r := rules
		r.SubscriptionPrice = price
		if (ValidateRules(r) == nil) != ok {
			t.Fatalf("price %d", price)
		}
	}
}

func TestQuotePreservesOtherReservationsAfterSomeLotsExpire(t *testing.T) {
	first := Appointment{ID: "first", UserID: "customer", WashID: "wash", StartAt: now + DayMillis, DurationMinutes: 40, Total: 800, BonusSpend: 240, Status: StatusExpected}
	lots := []BonusLot{
		{ID: "expired", UserID: "customer", OwnerID: "network", Amount: 200, Remaining: 200, ExpiresAt: now, CreatedAt: now - 1000},
		{ID: "valid", UserID: "customer", OwnerID: "network", Amount: 300, Remaining: 300, ExpiresAt: now + 3*DayMillis, CreatedAt: now},
	}
	q, err := Quote(first, rules, lots, 240, now)
	if err != nil {
		t.Fatal(err)
	}
	if q.BonusSpend != 60 || q.MoneyPaid != 740 || q.Cashback != 74 {
		t.Fatalf("quote %+v", q)
	}
}

var day = time.Date(2026, 10, 2, 0, 0, 0, 0, Zone).UnixMilli()

func at(hour int) int64               { return AtHour(day, hour) }
func atMinute(hour, minute int) int64 { return at(hour) + int64(minute)*60_000 }

var testWash = Wash{ID: "wash", OwnerID: "network", Posts: 2, Published: true, Open: true}
var testService = Service{ID: "service", WashID: "wash", Name: "Мойка", Price: 800, DurationMinutes: 70, Enabled: true}

func booking(id string, post int, status AppointmentStatus) Appointment {
	return Appointment{ID: id, UserID: "user", WashID: "wash", ServiceIDs: []string{"service"}, StartAt: at(13),
		DurationMinutes: 70, Total: 800, Status: status, Post: post}
}

func TestAvailability(t *testing.T) {
	one := []Appointment{booking("one", 1, StatusExpected)}
	if AvailablePost(testWash, one, at(13), 70) != 2 {
		t.Fatal("second post should be free")
	}
	both := []Appointment{booking("one", 1, StatusExpected), booking("two", 2, StatusExpected)}
	if AvailablePost(testWash, both, at(14), 40) != 0 {
		t.Fatal("long service must block the next hour")
	}
	slots := AvailableSlots(testWash, []Service{testService}, both, day, []string{"service"}, at(8))
	if slices.Contains(slots, at(13)) || slices.Contains(slots, at(14)) || !slices.Contains(slots, at(15)) {
		t.Fatalf("slots %v", slots)
	}
	cancelled := []Appointment{booking("one", 1, StatusCancelled), booking("two", 2, StatusExpected)}
	if AvailablePost(testWash, cancelled, at(13), 70) != 1 {
		t.Fatal("cancelled booking must free its post")
	}
	slots = AvailableSlots(testWash, []Service{testService}, nil, day, []string{"service"}, at(10))
	if slices.Contains(slots, at(10)) || !slices.Contains(slots, at(20)) || slices.Contains(slots, at(21)) {
		t.Fatalf("closing/future slots %v", slots)
	}
	if FreePosts(testWash, one, at(12)) != 2 || FreePosts(testWash, one, at(13)) != 1 || FreePosts(testWash, one, at(15)) != 2 {
		t.Fatal("free posts")
	}
}

func TestQuarterHourSlotsAndOverlaps(t *testing.T) {
	service := testService
	service.DurationMinutes = 60
	services := []Service{service}

	free := AvailableSlots(testWash, services, nil, day, []string{"service"}, at(8))
	if !slices.Contains(free, atMinute(13, 15)) || !slices.Contains(free, atMinute(21, 0)) || slices.Contains(free, atMinute(21, 15)) {
		t.Fatalf("quarter-hour grid or closing time is wrong: %v", free)
	}

	both := []Appointment{booking("one", 1, StatusExpected), booking("two", 2, StatusExpected)}
	for i := range both {
		both[i].DurationMinutes = 60
	}
	busy := AvailableSlots(testWash, services, both, day, []string{"service"}, at(8))
	for _, start := range []int64{at(13), atMinute(13, 15), atMinute(13, 30), atMinute(13, 45)} {
		if slices.Contains(busy, start) {
			t.Fatalf("overlapping slot %d is available: %v", start, busy)
		}
	}
	if !slices.Contains(busy, at(14)) || !slices.Contains(busy, atMinute(14, 15)) {
		t.Fatalf("slots after both visits must be available: %v", busy)
	}
}

func TestStaggeredVisitsBlockOnlyTheirPosts(t *testing.T) {
	first := booking("first", 1, StatusExpected)
	first.DurationMinutes = 60
	second := booking("second", 2, StatusExpected)
	second.StartAt = atMinute(13, 15)
	second.DurationMinutes = 60
	appointments := []Appointment{first, second}

	if AvailablePost(testWash, appointments, atMinute(13, 15), 60) != 0 {
		t.Fatal("both posts must be occupied at 13:15")
	}
	if AvailablePost(testWash, appointments, at(14), 60) != 1 {
		t.Fatal("the first post must be available at 14:00 while the second is still occupied")
	}
	if AvailablePost(testWash, appointments, atMinute(14, 15), 60) != 1 {
		t.Fatal("both posts must be available at 14:15")
	}
}

func TestReservationEndsWithMoscowDay(t *testing.T) {
	past := Appointment{StartAt: now - 2*DayMillis, Status: StatusExpected}
	if IsReservationActive(past, now) {
		t.Fatal("past-day reservation is active")
	}
	if !IsReservationActive(Appointment{StartAt: StartOfDay(now), Status: StatusExpected}, now) {
		t.Fatal("today's reservation must stay active")
	}
}

func TestValidation(t *testing.T) {
	if NormalizePlate(" t 437 kk ") != "Т437КК" || !IsValidPlate("T437KK") {
		t.Fatal("plate normalization")
	}
	for _, p := range []string{"Z437KK", "Т43КК", "Т437-КК", "Т437КК797"} {
		if IsValidPlate(p) {
			t.Fatalf("plate %q accepted", p)
		}
	}
	for code, ok := range map[string]bool{"77": true, "797": true, "799": true, "01": true, "99": true, "777": true,
		"0": false, "7": false, "00": false, "100": false, "300": false, "1234": false, "43x": false, "ab": false} {
		if IsValidRegion(code) != ok {
			t.Fatalf("region %q", code)
		}
	}
	for _, p := range []string{"8 (985) 195-51-16", "+7 985 1955116", "9851955116"} {
		if NormalizePhone(p) != "+79851955116" {
			t.Fatalf("phone %q -> %q", p, NormalizePhone(p))
		}
	}
	if IsValidPhone("123") || IsValidPhone("+12025550123") || !IsValidPhone("+7 (985) 195-51-16") {
		t.Fatal("phone validation")
	}
	scores := map[string]int{"": 0, "weak": 1, "LanWash_2026": 4, "abcdefghijkl1": 2, "abcdefghijkl": 1,
		"Abcdefghij1": 3, "Abcdefghijk1": 4, "Ab1!": 3, "1": 1, "aB1": 2, "Abcdef1!": 4}
	for p, want := range scores {
		if got := PasswordScore(p); got != want {
			t.Fatalf("score(%q) = %d, want %d", p, got, want)
		}
	}
	for p, ok := range map[string]bool{"LanWash_2026": true, "LanWash8": true, "Abcdefghijk1": true,
		"weak1234": false, "Lw_2": false, "Lan Wash_2026": false, "abcdefghijkl1": false, "Ab1!": false} {
		if IsValidPassword(p) != ok {
			t.Fatalf("password %q", p)
		}
	}
	for h, ok := range map[string]bool{"08:00–22:00": true, "Круглосуточно": true, "22:00–08:00": false, "8:00–22:00": false, "08:00-22:00": false, "24:00–25:00": false} {
		if IsValidWashHours(h) != ok {
			t.Fatalf("hours %q", h)
		}
	}
}

func TestNearestToday(t *testing.T) {
	a := Appointment{ID: "a", WashID: "wash", UserID: "u", StartAt: AtHour(now, 10), Status: StatusExpected}
	b := Appointment{ID: "b", WashID: "wash", UserID: "u", StartAt: AtHour(now, 15), Status: StatusExpected}
	tomorrow := Appointment{ID: "c", WashID: "wash", UserID: "u", StartAt: AtHour(now, 10) + DayMillis, Status: StatusExpected}
	got := NearestToday([]Appointment{a, b, tomorrow}, "wash", "u", AtHour(now, 14))
	if got == nil || got.ID != "b" {
		t.Fatalf("nearest = %+v", got)
	}
	if NearestToday([]Appointment{tomorrow}, "wash", "u", AtHour(now, 14)) != nil {
		t.Fatal("tomorrow is not today")
	}
}
