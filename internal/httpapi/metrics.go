package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// Metrics — счётчики запросов в формате Prometheus без сторонних библиотек.
// Метка route — шаблон маршрута (r.Pattern), поэтому число рядов ограничено, а id и телефоны в метки не попадают.
type Metrics struct {
	mu       sync.Mutex
	requests map[string]*routeStats
}

type routeStats struct {
	byClass map[string]int64 // 2xx, 3xx, 4xx, 5xx
	seconds float64
	slow    int64 // дольше секунды
}

func NewMetrics() *Metrics { return &Metrics{requests: map[string]*routeStats{}} }

func (m *Metrics) observe(route string, status int, d time.Duration) {
	if m == nil {
		return
	}
	if route == "" {
		route = "unmatched"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.requests[route]
	if st == nil {
		st = &routeStats{byClass: map[string]int64{}}
		m.requests[route] = st
	}
	st.byClass[fmt.Sprintf("%dxx", status/100)]++
	st.seconds += d.Seconds()
	if d > time.Second {
		st.slow++
	}
}

// Gauge — значение, которое считается в момент запроса метрик (пул базы, диск, обслуживание).
type Gauge struct {
	Name, Help string
	Value      func() float64
}

// Handler отдаёт /metrics. Слушать его стоит только на внутреннем адресе (METRICS_ADDR).
func (m *Metrics) Handler(gauges []Gauge) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		m.write(w, gauges)
	})
}

func (m *Metrics) write(w io.Writer, gauges []Gauge) {
	m.mu.Lock()
	routes := make([]string, 0, len(m.requests))
	for r := range m.requests {
		routes = append(routes, r)
	}
	sort.Strings(routes)
	var b strings.Builder
	b.WriteString("# HELP lanwash_http_requests_total HTTP-запросы по маршруту и классу ответа.\n# TYPE lanwash_http_requests_total counter\n")
	for _, r := range routes {
		classes := make([]string, 0, 4)
		for c := range m.requests[r].byClass {
			classes = append(classes, c)
		}
		sort.Strings(classes)
		for _, c := range classes {
			fmt.Fprintf(&b, "lanwash_http_requests_total{route=%q,code=%q} %d\n", r, c, m.requests[r].byClass[c])
		}
	}
	b.WriteString("# HELP lanwash_http_request_seconds_total Суммарное время ответа по маршруту.\n# TYPE lanwash_http_request_seconds_total counter\n")
	for _, r := range routes {
		fmt.Fprintf(&b, "lanwash_http_request_seconds_total{route=%q} %g\n", r, m.requests[r].seconds)
	}
	b.WriteString("# HELP lanwash_http_slow_requests_total Ответы дольше секунды.\n# TYPE lanwash_http_slow_requests_total counter\n")
	for _, r := range routes {
		fmt.Fprintf(&b, "lanwash_http_slow_requests_total{route=%q} %d\n", r, m.requests[r].slow)
	}
	m.mu.Unlock()
	fmt.Fprintf(&b, "# TYPE lanwash_goroutines gauge\nlanwash_goroutines %d\n", runtime.NumGoroutine())
	for _, g := range gauges {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n%s %g\n", g.Name, g.Help, g.Name, g.Name, g.Value())
	}
	_, _ = io.WriteString(w, b.String())
}
