package httpapi_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/mixelka75/lanwash-backend/internal/domain"
)

func TestNetworkTrialInvoicesAndPaidRenewals(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	var application domain.WashApplication
	e.must(http.MethodPost, "/v1/wash-applications", w.owner, map[string]any{
		"contactName": "Пётр Владелец", "phone": "+79000000002", "washName": "Вторая мойка", "address": "Москва, ул. Вторая, 2",
		"posts": 1, "services": []map[string]any{{"name": "Комплексная", "price": 700, "durationMinutes": 60}},
	}, &application)
	if code := e.call(http.MethodPost, "/v1/wash-applications/"+application.ID+"/decision", w.admin,
		map[string]any{"approve": true, "latitude": 55.75, "longitude": 37.62}, nil); code != http.StatusBadRequest {
		t.Fatalf("second wash must require an active network: HTTP %d", code)
	}

	var network domain.WashNetwork
	e.must(http.MethodPost, "/v1/network", w.owner, map[string]string{"name": "Чистые колёса"}, &network)
	if network.Price != 1490 || network.BillingPeriod != domain.NetworkTrial || network.ValidUntil != start+30*domain.DayMillis {
		t.Fatalf("trial network: %+v", network)
	}
	e.must(http.MethodPost, "/v1/wash-applications/"+application.ID+"/decision", w.admin,
		map[string]any{"approve": true, "latitude": 55.75, "longitude": 37.62}, nil)
	if code := e.call(http.MethodPost, "/v1/network", w.owner, map[string]string{"name": "Другая сеть"}, nil); code != http.StatusBadRequest {
		t.Fatalf("second activation must be rejected: HTTP %d", code)
	}
	if code := e.call(http.MethodPost, "/v1/payments", w.owner, map[string]string{"kind": "network", "networkName": "Старая оплата"}, nil); code != http.StatusGone {
		t.Fatalf("legacy one-time payment must be disabled: HTTP %d", code)
	}

	var month domain.NetworkInvoice
	e.must(http.MethodPost, "/v1/network-invoices", w.owner, map[string]string{"period": "MONTH"}, &month)
	if month.Amount != 2280 || month.Status != "REQUESTED" {
		t.Fatalf("month invoice: %+v", month)
	}
	var duplicate domain.NetworkInvoice
	e.must(http.MethodPost, "/v1/network-invoices", w.owner, map[string]string{"period": "MONTH"}, &duplicate)
	if duplicate.ID != month.ID {
		t.Fatalf("duplicate invoice created: %s != %s", duplicate.ID, month.ID)
	}
	var year domain.NetworkInvoice
	e.must(http.MethodPost, "/v1/network-invoices", w.owner, map[string]string{"period": "YEAR"}, &year)
	if year.Amount != 22800 {
		t.Fatalf("year invoice: %+v", year)
	}
	if code := e.call(http.MethodPost, "/v1/network-invoices/"+month.ID+"/paid", w.owner, nil, nil); code != http.StatusForbidden {
		t.Fatalf("owner must not mark an invoice paid: HTTP %d", code)
	}

	e.must(http.MethodPost, "/v1/network-invoices/"+month.ID+"/paid", w.admin, nil, &month)
	if month.Status != "PAID" || month.PaidAt == nil {
		t.Fatalf("paid month invoice: %+v", month)
	}
	monthDeadline := time.UnixMilli(network.ValidUntil).In(domain.Zone).AddDate(0, 1, 0).UnixMilli()
	network = e.snapshot(w.owner).Networks[0]
	if network.ValidUntil != monthDeadline || network.BillingPeriod != domain.NetworkMonth {
		t.Fatalf("month renewal: %+v, want %d", network, monthDeadline)
	}

	e.must(http.MethodPost, "/v1/network-invoices/"+year.ID+"/paid", w.admin, nil, &year)
	yearDeadline := time.UnixMilli(monthDeadline).In(domain.Zone).AddDate(0, 10, 0).UnixMilli()
	network = e.snapshot(w.owner).Networks[0]
	if network.ValidUntil != yearDeadline || network.BillingPeriod != domain.NetworkYear {
		t.Fatalf("year renewal: %+v, want %d", network, yearDeadline)
	}
	var invoices []domain.NetworkInvoice
	e.must(http.MethodGet, "/v1/network-invoices", w.admin, nil, &invoices)
	if len(invoices) != 2 || invoices[0].Status != "PAID" || invoices[1].Status != "PAID" {
		t.Fatalf("invoice history: %+v", invoices)
	}
}
