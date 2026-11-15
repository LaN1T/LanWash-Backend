package httpapi_test

// Тесты исправлений по аудиту безопасности: условия оплаченного абонемента, сверка оплаты с провайдером,
// пределы записей и чеков, свой чек кассира, защита входа.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mixelka75/lanwash-backend/internal/app"
	"github.com/mixelka75/lanwash-backend/internal/domain"
	"github.com/mixelka75/lanwash-backend/internal/payments"
)

// fakeYooKassa отвечает как ЮKassa: платёж создаётся, статус задаёт тест.
type fakeYooKassa struct {
	mu     sync.Mutex
	result payments.Result
}

func (*fakeYooKassa) Name() string { return "yookassa" }

func (*fakeYooKassa) Create(_ context.Context, req payments.CreateRequest) (payments.Created, error) {
	return payments.Created{ProviderID: "yk-" + req.PaymentID, ConfirmationURL: "https://yookassa.test/" + req.PaymentID}, nil
}

func (f *fakeYooKassa) Status(context.Context, string) (payments.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.result, nil
}

func (f *fakeYooKassa) set(r payments.Result) {
	f.mu.Lock()
	f.result = r
	f.mu.Unlock()
}

func (e *env) plan(w world) domain.SubscriptionPlan {
	e.t.Helper()
	var plan domain.SubscriptionPlan
	e.must(http.MethodPost, "/v1/subscription-plans", w.owner, map[string]any{"title": "5 комплексных", "visits": 5, "price": 2500,
		"validityDays": 60, "maxVisitTotal": 1000}, &plan)
	return plan
}

// Владелец изменил абонемент, пока клиент платил: клиент получает условия, за которые заплатил.
func TestSubscriptionKeepsPaidTerms(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	plan := e.plan(w)
	var p app.Payment
	e.must(http.MethodPost, "/v1/payments", w.client, map[string]string{"kind": "subscription", "planId": plan.ID}, &p)
	e.must(http.MethodPatch, "/v1/subscription-plans/"+plan.ID, w.owner, map[string]any{"title": "20 комплексных", "visits": 20,
		"price": 5000, "validityDays": 365, "maxVisitTotal": 1000, "active": true}, nil)
	resp, err := http.PostForm(p.ConfirmationURL, url.Values{"action": {"succeed"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	subs := e.snapshot(w.client).Subscriptions
	if len(subs) != 1 || subs[0].TotalVisits != 5 || subs[0].Title != "5 комплексных" || p.Amount != 2500 {
		t.Fatalf("subscription: %+v, paid %d", subs, p.Amount)
	}
}

// Статус «оплачен» от провайдера с другой суммой или чужим платежом не выдаёт абонемент.
func TestProviderPaymentMustMatch(t *testing.T) {
	fake := &fakeYooKassa{}
	e := setup(t, func(string) payments.Provider { return fake })
	w := e.onboard()
	plan := e.plan(w)
	var p app.Payment
	e.must(http.MethodPost, "/v1/payments", w.client, map[string]string{"kind": "subscription", "planId": plan.ID}, &p)

	for name, r := range map[string]payments.Result{
		"amount":   {Status: payments.Succeeded, Amount: "1.00", Currency: "RUB", PaymentID: p.ID},
		"currency": {Status: payments.Succeeded, Amount: "2500.00", Currency: "USD", PaymentID: p.ID},
		"payment":  {Status: payments.Succeeded, Amount: "2500.00", Currency: "RUB", PaymentID: "payment-other"},
	} {
		fake.set(r)
		var got app.Payment
		e.must(http.MethodGet, "/v1/payments/"+p.ID, w.client, nil, &got)
		if got.Status != "pending" || len(e.snapshot(w.client).Subscriptions) != 0 {
			t.Fatalf("%s mismatch accepted: %+v", name, got)
		}
	}
	fake.set(payments.Result{Status: payments.Succeeded, Amount: "2500.00", Currency: "RUB", PaymentID: p.ID})
	var got app.Payment
	e.must(http.MethodGet, "/v1/payments/"+p.ID, w.client, nil, &got)
	if got.Status != "succeeded" || len(e.snapshot(w.client).Subscriptions) != 1 {
		t.Fatalf("matching payment: %+v", got)
	}
	// Тестовая страница не оплачивает платёж настоящего провайдера.
	if code := e.call(http.MethodGet, "/pay/test/"+p.ID, "", nil, nil); code != http.StatusNotFound {
		t.Fatalf("test gateway page for provider payment: HTTP %d", code)
	}
}

// Запись — не дальше горизонта и не больше 10 предстоящих записей у клиента.
func TestBookingLimits(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	bookAt := func(day int64, hour int) int {
		return e.call(http.MethodPost, "/v1/appointments", w.client, map[string]any{"washId": w.washID, "carId": w.carID,
			"serviceIds": []string{w.baseService}, "startAt": domain.AtHour(start+day*domain.DayMillis, hour)}, nil)
	}
	if code := bookAt(domain.BookingHorizonDays, 12); code != http.StatusBadRequest {
		t.Fatalf("beyond horizon: HTTP %d", code)
	}
	booked := 0
	for day := int64(0); booked < domain.MaxUpcomingBookings; day++ {
		for _, hour := range []int{12, 14, 16, 18} {
			if booked == domain.MaxUpcomingBookings {
				break
			}
			if code := bookAt(day, hour); code != http.StatusCreated {
				t.Fatalf("booking %d: HTTP %d", booked+1, code)
			}
			booked++
		}
	}
	if code := bookAt(5, 12); code != http.StatusBadRequest {
		t.Fatalf("booking over the cap: HTTP %d", code)
	}
}

// Чеки: не больше трёх ожидающих в одной мойке и десяти в сутки; свой чек кассир не одобряет.
func TestReceiptLimits(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	submit := func(token string) (int, domain.ReceiptClaim) {
		var claim domain.ReceiptClaim
		code := e.call(http.MethodPost, "/v1/receipts", token, map[string]any{"washId": w.washID, "amount": 500}, &claim)
		return code, claim
	}
	sent := 0
	for sent < 10 {
		var batch []string
		for i := 0; i < 3 && sent < 10; i++ {
			code, claim := submit(w.client)
			if code != http.StatusCreated {
				t.Fatalf("receipt %d: HTTP %d", sent+1, code)
			}
			batch = append(batch, claim.ID)
			sent++
		}
		if len(batch) == 3 {
			if code, _ := submit(w.client); code != http.StatusBadRequest {
				t.Fatalf("fourth pending receipt: HTTP %d", code)
			}
		}
		for _, id := range batch {
			e.must(http.MethodPost, "/v1/receipts/"+id+"/decision", w.employee, map[string]bool{"approve": false}, nil)
		}
	}
	if code, _ := submit(w.client); code != http.StatusBadRequest {
		t.Fatalf("eleventh receipt a day: HTTP %d", code)
	}

	// Кассир с клиентским аккаунтом на свой телефон.
	var own app.LoginResult
	e.must(http.MethodPost, "/v1/auth/register", "", map[string]string{"app": "client", "name": "Ирина",
		"phone": "+79000000003", "password": "Client2026pass"}, &own)
	_, claim := submit(own.Token)
	if code := e.call(http.MethodPost, "/v1/receipts/"+claim.ID+"/decision", w.employee, map[string]bool{"approve": true}, nil); code != http.StatusForbidden {
		t.Fatalf("employee approves own receipt: HTTP %d", code)
	}
	var colleague domain.Employee
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/employees", w.owner, map[string]string{"name": "Олег Кассир",
		"position": "Кассир", "phone": "+79000000008"}, &colleague)
	other := e.login("business", "+79000000008", colleague.TemporaryPassword)
	e.must(http.MethodPost, "/v1/receipts/"+claim.ID+"/decision", other, map[string]bool{"approve": true}, nil)
}

// Вход: cookie-сессия только JSON-запросом; неудачные попытки запирают пару «телефон + IP», удачный вход её сбрасывает.
func TestLoginProtection(t *testing.T) {
	e := setup(t, testGateway)
	e.onboard()

	req, _ := http.NewRequest(http.MethodPost, e.url+"/v1/auth/login", strings.NewReader(
		`{"app":"client","phone":"+79000000004","password":"Client2026pass","cookie":true,"x":"="}`))
	req.Header.Set("Content-Type", "text/plain")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || len(resp.Cookies()) != 0 {
		t.Fatalf("form login with cookie: HTTP %d", resp.StatusCode)
	}

	attempt := func(password string) int {
		return e.call(http.MethodPost, "/v1/auth/login", "", map[string]string{"app": "client", "phone": "+79000000004",
			"password": password}, nil)
	}
	for i := 0; i < 9; i++ {
		if code := attempt("Wrong2026pass"); code != http.StatusUnauthorized && code != http.StatusBadRequest {
			t.Fatalf("failed attempt %d: HTTP %d", i+1, code)
		}
	}
	if code := attempt("Client2026pass"); code != http.StatusOK {
		t.Fatalf("correct password after 9 failures: HTTP %d", code)
	}
	for i := 0; i < 10; i++ {
		attempt("Wrong2026pass")
	}
	if code := attempt("Client2026pass"); code != http.StatusTooManyRequests {
		t.Fatalf("after 10 more failures: HTTP %d", code)
	}
}

// Без ЮKassa и тестового шлюза оплата не начинается: понятный ответ вместо «попробуйте позже» и без отменённых платежей в базе.
func TestPaymentsDisabled(t *testing.T) {
	e := setup(t, func(string) payments.Provider { return payments.Disabled{} })
	w := e.onboard()
	plan := e.plan(w)
	for _, c := range []struct {
		token string
		body  map[string]string
	}{
		{w.client, map[string]string{"kind": "subscription", "planId": plan.ID}},
		{w.owner, map[string]string{"kind": "network", "networkName": "Чистые колёса"}},
	} {
		code, raw := e.send(http.MethodPost, "/v1/payments", c.token, c.body, nil)
		if code != http.StatusServiceUnavailable || !strings.Contains(raw, "Оплата пока недоступна") {
			t.Fatalf("%s: HTTP %d %s", c.body["kind"], code, raw)
		}
	}
	var count int
	if err := e.pool.QueryRow(context.Background(), `select count(*) from payments`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("payments in db: %d, %v", count, err)
	}
}
