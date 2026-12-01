package httpapi_test

import (
	"net/http"
	"testing"
)

func TestWashApplicationContactPhone(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()

	snapshot := e.snapshot(w.owner)
	if len(snapshot.Washes) != 1 || snapshot.Washes[0].ContactPhone != "+79000000022" {
		t.Fatalf("wash contact phone was not normalized and published: %+v", snapshot.Washes)
	}

	code := e.call(http.MethodPost, "/v1/wash-applications", w.owner, map[string]any{
		"contactPhone": "123", "washName": "Другая мойка", "address": "Москва, ул. Другая, 2", "posts": 1,
		"services": []map[string]any{{"name": "Комплексная", "price": 700, "durationMinutes": 60}},
	}, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("invalid contact phone: HTTP %d", code)
	}
}
