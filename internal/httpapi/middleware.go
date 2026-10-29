// Package httpapi — HTTP API для приложений LanWash и LanWash Бизнес.
package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mixelka75/lanwash-backend/internal/app"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

type ctxKey int

const actorKey ctxKey = 1

func actorFrom(r *http.Request) *app.Actor {
	a, _ := r.Context().Value(actorKey).(*app.Actor)
	return a
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// logRequests пишет метод, шаблон маршрута, код и время. Тела запросов, токены и телефоны в лог не попадают.
// cors разрешает сайтам из CORS_ORIGINS звать API из браузера. Куки не используются, поэтому credentials не нужны.
func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && slices.Contains(s.cfg.CORSOrigins, origin) && strings.HasPrefix(r.URL.Path, "/v1/") {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Add("Vary", "Origin")
			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE")
				h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
				h.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := r.Header.Get("X-Request-ID")
		if id == "" || len(id) > 64 {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			id = hex.EncodeToString(b)
		}
		w.Header().Set("X-Request-ID", id)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if rec := recover(); rec != nil {
				s.log.Error("panic", "request_id", id, "panic", rec)
				writeError(sw, &domain.Error{Status: http.StatusInternalServerError, Message: internalMessage})
			}
			s.log.Info("request", "request_id", id, "method", r.Method, "route", r.Pattern, "status", sw.status,
				"ms", time.Since(start).Milliseconds())
		}()
		next.ServeHTTP(sw, r)
	})
}

const internalMessage = "Ошибка сервера. Попробуйте позже"

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	if e, ok := domain.AsError(err); ok {
		writeJSON(w, e.Status, map[string]string{"error": e.Message})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": internalMessage})
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if _, ok := domain.AsError(err); !ok {
		if errors.Is(err, context.Canceled) {
			return
		}
		s.log.Error("handler", "route", r.Pattern, "err", err)
	}
	writeError(w, err)
}

// decode читает JSON-тело не больше 1 МБ.
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return domain.Invalid("Некорректный запрос")
	}
	return nil
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if t, ok := strings.CutPrefix(h, "Bearer "); ok {
		return strings.TrimSpace(t)
	}
	return ""
}

// withActor подставляет пользователя, если есть токен. required — без входа ответ 401.
func (s *Server) withActor(required bool, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearer(r)
		if token == "" {
			if required {
				writeError(w, domain.ErrSignIn)
				return
			}
			h(w, r)
			return
		}
		actor, err := s.svc.Authenticate(r.Context(), token)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), actorKey, actor)))
	}
}

func (s *Server) auth(h http.HandlerFunc) http.HandlerFunc     { return s.withActor(true, h) }
func (s *Server) optional(h http.HandlerFunc) http.HandlerFunc { return s.withActor(false, h) }

// clientIP: за обратным прокси (Caddy) берём последний адрес из X-Forwarded-For — его добавил сам прокси.
func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// limiter — счётчик попыток в фиксированном окне, в памяти процесса.
type limiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string]*window
}

type window struct {
	start time.Time
	count int
}

func newLimiter(limit int, per time.Duration) *limiter {
	return &limiter{limit: limit, window: per, hits: map[string]*window{}}
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.hits) > 50_000 {
		for k, v := range l.hits {
			if now.Sub(v.start) > l.window {
				delete(l.hits, k)
			}
		}
	}
	w, ok := l.hits[key]
	if !ok || now.Sub(w.start) > l.window {
		l.hits[key] = &window{start: now, count: 1}
		return true
	}
	w.count++
	return w.count <= l.limit
}

var errTooMany = &domain.Error{Status: http.StatusTooManyRequests, Message: "Слишком много попыток. Подождите несколько минут"}

func (s *Server) limit(l *limiter, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !l.allow(s.clientIP(r)) {
			writeError(w, errTooMany)
			return
		}
		h(w, r)
	}
}
