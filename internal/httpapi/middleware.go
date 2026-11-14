// Package httpapi — HTTP API для приложений LanWash и LanWash Бизнес.
package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mixelka75/lanwash-backend/internal/app"
	"github.com/mixelka75/lanwash-backend/internal/auth"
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
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		// API не встраивается во фреймы; HTML-страницы оплаты задают свой CSP сами.
		h.Set("X-Frame-Options", "DENY")
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		}
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if rec := recover(); rec != nil {
				s.log.Error("panic", "request_id", id, "panic", rec)
				writeError(sw, &domain.Error{Status: http.StatusInternalServerError, Message: internalMessage})
			}
			elapsed := time.Since(start)
			s.cfg.Metrics.observe(r.Pattern, sw.status, elapsed)
			s.log.Info("request", "request_id", id, "method", r.Method, "route", r.Pattern, "status", sw.status,
				"ms", elapsed.Milliseconds())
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

var errPasswordBusy = &domain.Error{Status: http.StatusServiceUnavailable, Message: "Сервер перегружен. Попробуйте через минуту"}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, auth.ErrBusy) {
		s.log.Warn("password hashing busy", "route", r.Pattern)
		writeError(w, errPasswordBusy)
		return
	}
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

// sessionCookie — имя cookie веб-сессии (HttpOnly, SameSite=Strict). Приложения Android шлют токен в Authorization.
const sessionCookie = "lw_session"

var errCSRF = &domain.Error{Status: http.StatusForbidden, Message: "Сессия устарела. Обновите страницу и повторите действие"}

// withActor подставляет пользователя по Bearer-токену или cookie веб-сессии. required — без входа ответ 401.
// Для cookie-сессии изменяющие запросы обязаны прислать X-CSRF-Token, привязанный к сессии.
func (s *Server) withActor(required bool, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, viaCookie := bearer(r), false
		if token == "" {
			if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
				token, viaCookie = c.Value, true
			}
		}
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
			if viaCookie {
				s.clearSessionCookie(w)
			}
			s.fail(w, r, err)
			return
		}
		actor.ViaCookie = viaCookie
		if viaCookie && r.Method != http.MethodGet && r.Method != http.MethodHead && !s.svc.CheckCSRF(actor, r.Header.Get("X-CSRF-Token")) {
			writeError(w, errCSRF)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), actorKey, actor)))
	}
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/v1/", HttpOnly: true, Secure: s.svc.SecureCookies(),
		SameSite: http.SameSiteStrictMode, MaxAge: int(app.MaxSessionAge.Seconds())})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/v1/", HttpOnly: true, Secure: s.svc.SecureCookies(),
		SameSite: http.SameSiteStrictMode, MaxAge: -1})
}

func (s *Server) auth(h http.HandlerFunc) http.HandlerFunc     { return s.withActor(true, h) }
func (s *Server) optional(h http.HandlerFunc) http.HandlerFunc { return s.withActor(false, h) }

// clientIP: за обратным прокси (Caddy) берём последний адрес из X-Forwarded-For — его добавил сам прокси.
// limitKey — ключ лимитов для адреса. IPv6 сводится к сети /64: обычно она целиком у одного абонента,
// и смена адреса внутри неё не должна обходить лимиты.
func limitKey(ip netip.Addr) string {
	ip = ip.Unmap()
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}

// clientIP — адрес клиента для лимитов попыток. За прокси (TRUST_PROXY) адрес берётся из X-Forwarded-For справа налево
// с пропуском loopback: на сервере перед API стоят Caddy и nginx, и каждый дописывает свой адрес. Левые элементы
// заголовка присылает сам клиент, им не верим.
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		host = limitKey(ip)
	}
	if !s.cfg.TrustProxy {
		return host
	}
	hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		if hop == "" {
			continue
		}
		ip, err := netip.ParseAddr(hop)
		if err != nil {
			return hop
		}
		if !ip.IsLoopback() {
			return limitKey(ip)
		}
	}
	return host
}

// limiter — счётчик попыток в фиксированном окне, в памяти процесса.
type limiter struct {
	mu        sync.Mutex
	limit     int
	window    time.Duration
	hits      map[string]*window
	lastSweep time.Time
}

type window struct {
	start time.Time
	count int
}

// limiterMaxKeys — потолок памяти лимитера: ключи (телефон, IP) задаёт клиент, и без потолка карта растёт бесконечно.
const limiterMaxKeys = 200_000

func newLimiter(limit int, per time.Duration) *limiter {
	return &limiter{limit: limit, window: per, hits: map[string]*window{}}
}

// sweep убирает истёкшие окна не чаще раза в минуту: полный обход карты на каждом запросе давал бы O(n) под мьютексом.
func (l *limiter) sweep(now time.Time) {
	if len(l.hits) < limiterMaxKeys/4 || now.Sub(l.lastSweep) < time.Minute {
		return
	}
	l.lastSweep = now
	for k, v := range l.hits {
		if now.Sub(v.start) > l.window {
			delete(l.hits, k)
		}
	}
	if len(l.hits) >= limiterMaxKeys {
		l.hits = map[string]*window{}
	}
}

func (l *limiter) current(key string, now time.Time) *window {
	l.sweep(now)
	w, ok := l.hits[key]
	if !ok || now.Sub(w.start) > l.window {
		w = &window{start: now}
		l.hits[key] = w
	}
	return w
}

// allow считает попытку и отвечает, укладывается ли она в лимит.
func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.current(key, time.Now())
	w.count++
	return w.count <= l.limit
}

// blocked — лимит уже исчерпан; попытка не считается.
func (l *limiter) blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.hits[key]
	return ok && time.Since(w.start) <= l.window && w.count >= l.limit
}

// fail считает неудачную попытку.
func (l *limiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.current(key, time.Now()).count++
}

func (l *limiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hits, key)
}

var errTooMany = &domain.Error{Status: http.StatusTooManyRequests, Message: "Слишком много попыток. Подождите несколько минут"}

// limitUser — лимит на пользователя (после s.auth); без входа — на IP.
func (s *Server) limitUser(l *limiter, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := s.clientIP(r)
		if a := actorFrom(r); a != nil {
			key = "user:" + a.User.ID
		}
		if !l.allow(key) {
			writeError(w, errTooMany)
			return
		}
		h(w, r)
	}
}

// jsonBody — запрос пришёл с Content-Type: application/json. Обычная HTML-форма другого сайта такой заголовок
// поставить не может, а запрос fetch с ним требует разрешения CORS.
func jsonBody(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "application/json"
}

func (s *Server) limit(l *limiter, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !l.allow(s.clientIP(r)) {
			writeError(w, errTooMany)
			return
		}
		h(w, r)
	}
}
