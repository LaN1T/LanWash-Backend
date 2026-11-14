package httpapi

import (
	"net/http"
	"strconv"
	"testing"
	"time"
)

func TestClientIPBehindLocalProxies(t *testing.T) {
	s := &Server{cfg: Config{TrustProxy: true}}
	for xff, want := range map[string]string{
		"203.0.113.7, 127.0.0.1":           "203.0.113.7", // Caddy → nginx → API
		"203.0.113.7":                      "203.0.113.7",
		"10.1.1.1, 203.0.113.7, 127.0.0.1": "203.0.113.7",       // левые элементы прислал клиент
		"2001:db8:0:1:2:3:4:5, ::1":        "2001:db8:0:1::/64", // IPv6 — сеть /64 абонента
		"::ffff:203.0.113.7, 127.0.0.1":    "203.0.113.7",
		"127.0.0.1, 127.0.0.1":             "198.51.100.2", // одни прокси — адрес соединения
		"":                                 "198.51.100.2",
	} {
		r := &http.Request{RemoteAddr: "198.51.100.2:5000", Header: http.Header{}}
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		if got := s.clientIP(r); got != want {
			t.Errorf("X-Forwarded-For %q: got %s, want %s", xff, got, want)
		}
	}
	direct := &Server{cfg: Config{}}
	r := &http.Request{RemoteAddr: "198.51.100.2:5000", Header: http.Header{"X-Forwarded-For": {"203.0.113.7"}}}
	if got := direct.clientIP(r); got != "198.51.100.2" {
		t.Errorf("without TRUST_PROXY: got %s", got)
	}
}

// Неудачные попытки запирают только свою пару, удачный вход сбрасывает счётчик, и карта не растёт бесконечно.
func TestLimiterFailures(t *testing.T) {
	l := newLimiter(3, time.Minute)
	for i := 0; i < 3; i++ {
		if l.blocked("a") {
			t.Fatalf("blocked after %d failures", i)
		}
		l.fail("a")
	}
	if !l.blocked("a") || l.blocked("b") {
		t.Fatal("limit must apply to its own key only")
	}
	l.reset("a")
	if l.blocked("a") {
		t.Fatal("reset must unblock")
	}
	for i := 0; i < limiterMaxKeys+10; i++ {
		l.allow(strconv.Itoa(i))
		if i%(limiterMaxKeys/4) == 0 {
			l.lastSweep = time.Time{}
		}
	}
	if len(l.hits) > limiterMaxKeys {
		t.Fatalf("limiter holds %d keys", len(l.hits))
	}
}
