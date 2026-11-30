package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/mixelka75/lanwash-backend/internal/app"
	"github.com/mixelka75/lanwash-backend/internal/domain"
	"github.com/mixelka75/lanwash-backend/internal/payments"
)

func TestNetworkTrialCannotRestartAfterExpiry(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	var first domain.WashNetwork
	e.must(http.MethodPost, "/v1/network", w.owner, map[string]string{"name": "Первая сеть"}, &first)
	e.clock.Add(31 * domain.DayMillis)
	if code := e.call(http.MethodPost, "/v1/network", w.owner, map[string]string{"name": "Повторный TRIAL"}, nil); code != http.StatusBadRequest {
		t.Fatalf("expired trial restarted: HTTP %d", code)
	}
	network := e.snapshot(w.owner).Networks[0]
	if network.ValidUntil != first.ValidUntil || network.BillingPeriod != domain.NetworkTrial {
		t.Fatalf("expired trial changed after replay: %+v", network)
	}
	var invoice domain.NetworkInvoice
	e.must(http.MethodPost, "/v1/network-invoices", w.owner, map[string]string{"period": "MONTH"}, &invoice)
	if invoice.Status != "REQUESTED" {
		t.Fatalf("expired network cannot be renewed by invoice: %+v", invoice)
	}
}

func TestNetworkInvoiceUsesCurrentWashCountWhenPaid(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	e.must(http.MethodPost, "/v1/network", w.owner, map[string]string{"name": "Сеть"}, nil)
	var invoice domain.NetworkInvoice
	e.must(http.MethodPost, "/v1/network-invoices", w.owner, map[string]string{"period": "MONTH"}, &invoice)
	logo := e.upload("logo", "")
	var application domain.WashApplication
	e.must(http.MethodPost, "/v1/wash-applications", w.owner, map[string]any{
		"contactName": "Пётр Владелец", "phone": "+79000000002", "washName": "Вторая мойка", "address": "Москва, ул. Тестовая, 2",
		"posts": 1, "logoMediaId": logo, "services": []map[string]any{{"name": "Комплексная", "price": 700, "durationMinutes": 60}},
	}, &application)
	lat, lon := 55.75, 37.62
	e.must(http.MethodPost, "/v1/wash-applications/"+application.ID+"/decision", w.admin,
		map[string]any{"approve": true, "latitude": lat, "longitude": lon}, nil)
	if code := e.call(http.MethodPost, "/v1/network-invoices/"+invoice.ID+"/paid", w.admin, nil, nil); code != http.StatusBadRequest {
		t.Fatalf("stale invoice accepted: HTTP %d", code)
	}
	e.must(http.MethodPost, "/v1/network-invoices", w.owner, map[string]string{"period": "MONTH"}, &invoice)
	if invoice.Amount != 2280 || invoice.WashCount != 2 {
		t.Fatalf("invoice was not refreshed: %+v", invoice)
	}
	e.must(http.MethodPost, "/v1/network-invoices/"+invoice.ID+"/paid", w.admin, nil, &invoice)
	if invoice.Status != "PAID" {
		t.Fatalf("current invoice not paid: %+v", invoice)
	}
}

func TestLateProviderSuccessReconcilesPayment(t *testing.T) {
	fake := &fakeYooKassa{}
	e := setup(t, func(string) payments.Provider { return fake })
	w := e.onboard()
	plan := e.plan(w)
	var p app.Payment
	e.must(http.MethodPost, "/v1/payments", w.client, map[string]string{"kind": "subscription", "planId": plan.ID}, &p)
	e.clock.Add(2*60*60_000 + domain.DayMillis + 1)
	if err := e.svc.Maintain(context.Background()); err != nil {
		t.Fatal(err)
	}
	fake.set(payments.Result{Status: payments.Succeeded, Amount: "2500.00", Currency: "RUB", PaymentID: p.ID})
	notification := payments.Notification{}
	notification.Object.ID = "yk-" + p.ID
	if err := e.svc.HandleYooKassaNotification(context.Background(), notification); err != nil {
		t.Fatal(err)
	}
	e.must(http.MethodGet, "/v1/payments/"+p.ID, w.client, nil, &p)
	subscriptions := e.snapshot(w.client).Subscriptions
	if p.Status != "succeeded" || len(subscriptions) != 1 {
		t.Fatalf("late success not reconciled: payment=%+v subscriptions=%d", p, len(subscriptions))
	}
	if err := e.svc.HandleYooKassaNotification(context.Background(), notification); err != nil {
		t.Fatal(err)
	}
	if got := len(e.snapshot(w.client).Subscriptions); got != 1 {
		t.Fatalf("late success duplicated subscription: %d", got)
	}
}

func TestUnpublishedWashReviewsAreOwnerAndAdminOnly(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	clientID := *e.snapshot(w.client).CurrentUserID
	if _, err := e.pool.Exec(context.Background(), `insert into reviews (id, wash_id, author, rating, created_at, text, user_id)
		values ('review-hidden', $1, 'Анна', 5, $2, 'Скрытый отзыв', $3)`, w.washID, start, clientID); err != nil {
		t.Fatal(err)
	}
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/published", w.admin, map[string]bool{"published": false}, nil)
	for name, token := range map[string]string{"employee": w.employee, "client": w.client, "anonymous": ""} {
		if code := e.call(http.MethodGet, "/v1/washes/"+w.washID+"/reviews", token, nil, nil); code != http.StatusNotFound {
			t.Fatalf("%s read hidden reviews: HTTP %d", name, code)
		}
	}
	for name, token := range map[string]string{"owner": w.owner, "admin": w.admin} {
		var reviews []domain.Review
		e.must(http.MethodGet, "/v1/washes/"+w.washID+"/reviews", token, nil, &reviews)
		if len(reviews) != 1 {
			t.Fatalf("%s must read hidden reviews: %+v", name, reviews)
		}
	}
}
