package httpapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mixelka75/lanwash-backend/internal/app"
	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/domain"
	"github.com/mixelka75/lanwash-backend/internal/media"
	"github.com/mixelka75/lanwash-backend/internal/payments"
)

type Config struct {
	TrustProxy bool
	// Metrics — счётчики запросов для /metrics; nil — не считать.
	Metrics *Metrics
	// CORSOrigins — origin сайтов, которым браузер разрешает вызывать API без токена (например, анкета мойки на лендинге).
	CORSOrigins []string
}

type Server struct {
	svc *app.Service
	cfg Config
	log *slog.Logger

	loginIP, loginPhone, loginFails, register, anonymous, uploads *limiter
	// Лимиты на пользователя: поток записей, чеков, платежей и смен профиля раздувал бы снимки других пользователей.
	bookings, receipts, payments, profile, password *limiter
}

func New(svc *app.Service, cfg Config, log *slog.Logger) http.Handler {
	s := &Server{svc: svc, cfg: cfg, log: log,
		loginIP: newLimiter(30, time.Minute),
		// Неудачные входы: по паре «телефон + IP» и общий потолок на телефон. Удачный вход пару сбрасывает,
		// поэтому чужие попытки не запирают владельца номера после первых десяти.
		loginFails: newLimiter(10, 15*time.Minute),
		loginPhone: newLimiter(30, 15*time.Minute),
		register:   newLimiter(10, time.Hour),
		// Анкета мойки с сайта или из приложения: до 12 фото и сама заявка — запас на пару повторных попыток.
		anonymous: newLimiter(60, time.Hour),
		uploads:   newLimiter(120, time.Hour),
		bookings:  newLimiter(30, time.Hour),
		receipts:  newLimiter(20, time.Hour),
		payments:  newLimiter(20, time.Hour),
		profile:   newLimiter(20, time.Hour),
		password:  newLimiter(10, 15*time.Minute),
	}
	mux := http.NewServeMux()
	// healthz проверяет и базу: контейнер без связи с PostgreSQL помечается нездоровым.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.svc.Health(r.Context()); err != nil {
			s.log.Error("healthz", "err", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "db unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	mux.HandleFunc("POST /v1/auth/register", s.limit(s.register, s.handleRegister))
	mux.HandleFunc("POST /v1/auth/login", s.limit(s.loginIP, s.handleLogin))
	mux.HandleFunc("POST /v1/auth/logout", s.auth(s.handleLogout))
	mux.HandleFunc("GET /v1/session", s.auth(s.handleSession))
	mux.HandleFunc("GET /v1/snapshot", s.auth(s.handleSnapshot))
	mux.HandleFunc("PATCH /v1/me", s.auth(s.limitUser(s.profile, s.handleUpdateProfile)))
	mux.HandleFunc("POST /v1/me/password", s.auth(s.limitUser(s.password, s.handleChangePassword)))

	mux.HandleFunc("POST /v1/cars", s.auth(s.handleAddCar))
	mux.HandleFunc("POST /v1/cars/{id}/default", s.auth(s.handleDefaultCar))
	mux.HandleFunc("DELETE /v1/cars/{id}", s.auth(s.handleDeleteCar))

	mux.HandleFunc("POST /v1/appointments", s.auth(s.limitUser(s.bookings, s.handleCreateAppointment)))
	mux.HandleFunc("GET /v1/washes/{id}/schedule", s.auth(s.handleSchedule))
	mux.HandleFunc("GET /v1/washes/{id}/clients", s.auth(s.limitUser(s.bookings, s.handleScheduleClient)))
	mux.HandleFunc("POST /v1/washes/{id}/clients", s.auth(s.limitUser(s.bookings, s.handleCreateManagedClient)))
	mux.HandleFunc("POST /v1/washes/{id}/appointments", s.auth(s.limitUser(s.bookings, s.handleCreateManagedAppointment)))
	mux.HandleFunc("PATCH /v1/appointments/{id}/time", s.auth(s.limitUser(s.bookings, s.handleRescheduleAppointment)))
	mux.HandleFunc("POST /v1/appointments/{id}/cancel", s.auth(s.handleCancelAppointment))
	mux.HandleFunc("POST /v1/appointments/{id}/complete", s.auth(s.handleCompleteAppointment))
	mux.HandleFunc("POST /v1/appointments/{id}/subscription", s.auth(s.handleUseSubscription))
	mux.HandleFunc("POST /v1/appointments/{id}/arrival", s.auth(s.handleArrival))
	mux.HandleFunc("POST /v1/walk-ins", s.auth(s.handleWalkIn))
	mux.HandleFunc("GET /v1/clients/{id}", s.auth(s.handleClientCard))
	mux.HandleFunc("GET /v1/me/client-pass", s.auth(s.handleClientPass))
	mux.HandleFunc("POST /v1/client-passes/resolve", s.auth(s.handleResolveClientPass))

	mux.HandleFunc("POST /v1/receipts", s.auth(s.limitUser(s.receipts, s.handleSubmitReceipt)))
	mux.HandleFunc("POST /v1/receipts/{id}/decision", s.auth(s.handleDecideReceipt))

	mux.HandleFunc("POST /v1/media", s.limit(s.uploads, s.optional(s.handleUpload)))
	mux.HandleFunc("GET /v1/media/{id}", s.optional(s.handleMedia))

	mux.HandleFunc("POST /v1/wash-applications", s.optional(s.handleSubmitApplication))
	mux.HandleFunc("GET /v1/wash-applications", s.handleLookupApplications)
	mux.HandleFunc("POST /v1/wash-applications/{id}/decision", s.auth(s.handleDecideApplication))
	mux.HandleFunc("POST /v1/wash-applications/{id}/credentials", s.handleClaimCredentials)
	mux.HandleFunc("POST /v1/wash-applications/{id}/temporary-password", s.auth(s.handleReissueOwnerPassword))
	mux.HandleFunc("PATCH /v1/wash-applications/{id}", s.auth(s.handleUpdateApplication))

	mux.HandleFunc("PATCH /v1/washes/{id}", s.auth(s.handleUpdateWash))
	mux.HandleFunc("DELETE /v1/washes/{id}/cover", s.auth(s.handleRemoveCover))
	mux.HandleFunc("POST /v1/washes/{id}/services", s.auth(s.handleAddService))
	mux.HandleFunc("PATCH /v1/services/{id}", s.auth(s.handleUpdateService))
	mux.HandleFunc("POST /v1/washes/{id}/employees", s.auth(s.handleAddEmployee))
	mux.HandleFunc("POST /v1/employees/{id}/active", s.auth(s.handleEmployeeActive))
	mux.HandleFunc("PUT /v1/employees/{id}/availability", s.auth(s.handleSetAvailability))
	mux.HandleFunc("DELETE /v1/employees/{id}/availability/{day}", s.auth(s.handleDeleteAvailability))
	mux.HandleFunc("PUT /v1/loyalty-rules", s.auth(s.handleLoyaltyRules))
	mux.HandleFunc("POST /v1/subscription-plans", s.auth(s.handleSavePlan))
	mux.HandleFunc("PATCH /v1/subscription-plans/{id}", s.auth(s.handleSavePlan))
	mux.HandleFunc("PATCH /v1/admin/washes/{id}", s.auth(s.handleAdminUpdateWash))
	mux.HandleFunc("POST /v1/washes/{id}/published", s.auth(s.handlePublishWash))
	mux.HandleFunc("POST /v1/complaints/{id}/resolve", s.auth(s.handleResolveComplaint))
	mux.HandleFunc("GET /v1/reviews", s.auth(s.handleOwnerReviews))
	mux.HandleFunc("PUT /v1/reviews/{id}/reply", s.auth(s.handleReplyReview))
	mux.HandleFunc("GET /v1/washes/{id}/reviews", s.optional(s.handleReviews))
	mux.HandleFunc("POST /v1/washes/{id}/reviews", s.auth(s.handleSubmitReview))
	mux.HandleFunc("GET /v1/operations.csv", s.auth(s.handleExportCSV))
	mux.HandleFunc("GET /v1/history/operations", s.auth(s.handleOperationsHistory))
	mux.HandleFunc("GET /v1/history/appointments", s.auth(s.handleAppointmentsHistory))

	mux.HandleFunc("POST /v1/network", s.auth(s.limitUser(s.payments, s.handleActivateNetwork)))
	mux.HandleFunc("GET /v1/network-invoices", s.auth(s.handleNetworkInvoices))
	mux.HandleFunc("POST /v1/network-invoices", s.auth(s.limitUser(s.payments, s.handleCreateNetworkInvoice)))
	mux.HandleFunc("POST /v1/network-invoices/{id}/paid", s.auth(s.handleNetworkInvoicePaid))
	mux.HandleFunc("POST /v1/payments", s.auth(s.limitUser(s.payments, s.handleStartPayment)))
	mux.HandleFunc("GET /v1/payments/{id}", s.auth(s.handlePaymentStatus))
	mux.HandleFunc("POST /v1/payments/yookassa/webhook", s.handleYooKassaWebhook)
	mux.HandleFunc("GET /pay/return/{id}", s.handleReturnPage)
	mux.HandleFunc("GET /pay/test/{id}", s.handleTestGatewayPage)
	mux.HandleFunc("POST /pay/test/{id}", s.handleTestGatewayAction)

	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, domain.NotFound("Не найдено"))
	})
	return s.logRequests(s.cors(mux))
}

func ok(w http.ResponseWriter) { writeJSON(w, http.StatusOK, map[string]bool{"ok": true}) }

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var in struct {
		App, Name, Phone, Password string
		Cookie                     bool
	}
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	// Вход с cookie — только JSON-запросом: иначе форма чужого сайта могла бы войти в браузере жертвы в аккаунт атакующего.
	if in.Cookie && !jsonBody(r) {
		writeError(w, domain.Invalid("Некорректный запрос"))
		return
	}
	res, err := s.svc.Register(r.Context(), app.App(in.App), in.Name, in.Phone, in.Password)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.deliverSession(w, res, in.Cookie))
}

// deliverSession: веб-клиент (cookie: true) получает сессию в HttpOnly-cookie и CSRF-токен в теле — токен сессии
// в JavaScript не попадает. Остальные клиенты получают токен в теле, как раньше.
func (s *Server) deliverSession(w http.ResponseWriter, res app.LoginResult, cookie bool) app.LoginResult {
	if !cookie || res.Token == "" {
		return res
	}
	s.setSessionCookie(w, res.Token)
	res.CSRFToken = s.svc.CSRFToken(auth.HashToken(res.Token))
	res.Token = ""
	return res
}

// handleSession — кто вошёл, и CSRF-токен для cookie-сессии (веб-приложение запрашивает его после перезагрузки страницы).
func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	a := actorFrom(r)
	res := app.LoginResult{User: &a.User}
	if a.ViaCookie {
		res.CSRFToken = s.svc.CSRFToken(a.SessionHash)
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		App, Phone, Password, UserID string
		Cookie                       bool
	}
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if in.Cookie && !jsonBody(r) {
		writeError(w, domain.Invalid("Некорректный запрос"))
		return
	}
	phone := domain.NormalizePhone(in.Phone)
	pair := phone + "|" + s.clientIP(r)
	if s.loginFails.blocked(pair) || s.loginPhone.blocked(phone) {
		writeError(w, errTooMany)
		return
	}
	res, err := s.svc.Login(r.Context(), app.App(in.App), in.Phone, in.Password, in.UserID)
	if errors.Is(err, domain.ErrBadCredential) {
		s.loginFails.fail(pair)
		s.loginPhone.fail(phone)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.loginFails.reset(pair)
	writeJSON(w, http.StatusOK, s.deliverSession(w, res, in.Cookie))
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	a := actorFrom(r)
	if err := s.svc.Logout(r.Context(), a); err != nil {
		s.fail(w, r, err)
		return
	}
	if a.ViaCookie {
		s.clearSessionCookie(w)
	}
	ok(w)
}

// handleSnapshot отдаёт снимок с ETag: приложения опрашивают его каждые 30 секунд, и если данные не менялись,
// ответ — 304 без тела. Кэш браузера не используется (no-store): ETag клиент хранит сам и шлёт в If-None-Match.
func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	snap, err := s.svc.Snapshot(r.Context(), actorFrom(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	body, err := json.Marshal(snap)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	sum := sha256.Sum256(body)
	etag := `"` + base64.RawURLEncoding.EncodeToString(sum[:18]) + `"`
	h := w.Header()
	h.Set("ETag", etag)
	h.Set("Cache-Control", "no-store")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(body, '\n'))
}

// etagMatches понимает список значений и слабые ETag (W/"…"), которые могут добавить прокси при сжатии.
func etagMatches(header, etag string) bool {
	for _, v := range strings.Split(header, ",") {
		v = strings.TrimPrefix(strings.TrimSpace(v), "W/")
		if v == etag || v == "*" {
			return true
		}
	}
	return false
}

func (s *Server) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name, Phone string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	user, err := s.svc.UpdateProfile(r.Context(), actorFrom(r), in.Name, in.Phone)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, user)
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var in struct{ CurrentPassword, NewPassword string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.svc.ChangePassword(r.Context(), actorFrom(r), in.CurrentPassword, in.NewPassword); err != nil {
		s.fail(w, r, err)
		return
	}
	ok(w)
}

func (s *Server) handleAddCar(w http.ResponseWriter, r *http.Request) {
	var in struct{ Brand, Model, Plate, Region string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	car, err := s.svc.AddCar(r.Context(), actorFrom(r), in.Brand, in.Model, in.Plate, in.Region)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, car)
}

func (s *Server) handleDefaultCar(w http.ResponseWriter, r *http.Request) {
	s.simple(w, r, s.svc.SetDefaultCar(r.Context(), actorFrom(r), r.PathValue("id")))
}

func (s *Server) handleDeleteCar(w http.ResponseWriter, r *http.Request) {
	s.simple(w, r, s.svc.DeleteCar(r.Context(), actorFrom(r), r.PathValue("id")))
}

func (s *Server) simple(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ok(w)
}

func (s *Server) handleCreateAppointment(w http.ResponseWriter, r *http.Request) {
	var in app.CreateAppointmentInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	appt, err := s.svc.CreateAppointment(r.Context(), actorFrom(r), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, appt)
}

func (s *Server) handleSchedule(w http.ResponseWriter, r *http.Request) {
	schedule, err := s.svc.Schedule(r.Context(), actorFrom(r), r.PathValue("id"), r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, schedule)
}

func (s *Server) handleScheduleClient(w http.ResponseWriter, r *http.Request) {
	client, err := s.svc.ScheduleClient(r.Context(), actorFrom(r), r.PathValue("id"), r.URL.Query().Get("phone"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, client)
}

func (s *Server) handleCreateManagedClient(w http.ResponseWriter, r *http.Request) {
	var in app.ManagedClientInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	client, err := s.svc.CreateManagedClient(r.Context(), actorFrom(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, client)
}

func (s *Server) handleCreateManagedAppointment(w http.ResponseWriter, r *http.Request) {
	var in app.ManagedAppointmentInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	in.WashID = r.PathValue("id")
	appt, err := s.svc.CreateManagedAppointment(r.Context(), actorFrom(r), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, appt)
}

func (s *Server) handleRescheduleAppointment(w http.ResponseWriter, r *http.Request) {
	var in app.RescheduleInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	appt, err := s.svc.RescheduleAppointment(r.Context(), actorFrom(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, appt)
}

func (s *Server) handleSetAvailability(w http.ResponseWriter, r *http.Request) {
	var in app.AvailabilityInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	availability, err := s.svc.SetAvailability(r.Context(), actorFrom(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, availability)
}

func (s *Server) handleDeleteAvailability(w http.ResponseWriter, r *http.Request) {
	s.simple(w, r, s.svc.DeleteAvailability(r.Context(), actorFrom(r), r.PathValue("id"), r.PathValue("day")))
}

func (s *Server) handleCancelAppointment(w http.ResponseWriter, r *http.Request) {
	s.simple(w, r, s.svc.CancelAppointment(r.Context(), actorFrom(r), r.PathValue("id")))
}

func (s *Server) handleCompleteAppointment(w http.ResponseWriter, r *http.Request) {
	var in app.CompleteInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	appt, err := s.svc.CompleteAppointment(r.Context(), actorFrom(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, appt)
}

func (s *Server) handleUseSubscription(w http.ResponseWriter, r *http.Request) {
	var in struct{ SubscriptionID string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	appt, err := s.svc.UseSubscription(r.Context(), actorFrom(r), r.PathValue("id"), in.SubscriptionID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, appt)
}

func (s *Server) handleSubmitReceipt(w http.ResponseWriter, r *http.Request) {
	var in struct {
		WashID       string
		Amount       int
		PhotoMediaID *string
	}
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	claim, err := s.svc.SubmitReceipt(r.Context(), actorFrom(r), in.WashID, in.Amount, in.PhotoMediaID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, claim)
}

func (s *Server) handleDecideReceipt(w http.ResponseWriter, r *http.Request) {
	var in struct{ Approve bool }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	s.simple(w, r, s.svc.DecideReceipt(r.Context(), actorFrom(r), r.PathValue("id"), in.Approve))
}

// handleUpload принимает multipart/form-data: поле kind и файл file.
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	a := actorFrom(r)
	if a == nil && !s.anonymous.allow(s.clientIP(r)) {
		writeError(w, errTooMany)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, media.MaxSize+64<<10)
	reader, err := r.MultipartReader()
	if err != nil {
		writeError(w, domain.Invalid("Некорректный запрос"))
		return
	}
	kind := ""
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeError(w, domain.Invalid("Файл не загрузился. Попробуйте ещё раз"))
			return
		}
		switch part.FormName() {
		case "kind":
			raw, _ := io.ReadAll(io.LimitReader(part, 32))
			kind = strings.TrimSpace(string(raw))
		case "file":
			id, err := s.svc.UploadMedia(r.Context(), a, kind, part)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			writeJSON(w, http.StatusCreated, map[string]string{"id": id, "path": "media:" + id})
			return
		}
	}
	writeError(w, domain.Invalid("Файл не выбран"))
}

func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	f, err := s.svc.OpenMedia(r.Context(), actorFrom(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer f.File.Close()
	w.Header().Set("Content-Type", f.ContentType)
	w.Header().Set("Cache-Control", "private, max-age=86400, immutable")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	_, _ = io.Copy(w, f.File)
}

func (s *Server) handleSubmitApplication(w http.ResponseWriter, r *http.Request) {
	// Заявка без входа — лимит на IP, со входом — на пользователя.
	if !s.anonymous.allow(s.applicantKey(r)) {
		writeError(w, errTooMany)
		return
	}
	var in app.ApplicationInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	res, err := s.svc.SubmitApplication(r.Context(), actorFrom(r), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleLookupApplications(w http.ResponseWriter, r *http.Request) {
	var ids []string
	for _, id := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	apps, err := s.svc.LookupApplications(r.Context(), ids)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apps)
}

// handleClaimCredentials — одноразовая выдача временного пароля владельца. Токен — в теле, а не в адресе:
// адреса попадают в логи прокси и историю браузера.
func (s *Server) handleClaimCredentials(w http.ResponseWriter, r *http.Request) {
	if !s.anonymous.allow(s.clientIP(r)) {
		writeError(w, errTooMany)
		return
	}
	var in struct{ ClaimToken string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	creds, err := s.svc.ClaimCredentials(r.Context(), r.PathValue("id"), strings.TrimSpace(in.ClaimToken))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, creds)
}

func (s *Server) handleReissueOwnerPassword(w http.ResponseWriter, r *http.Request) {
	creds, err := s.svc.ReissueOwnerPassword(r.Context(), actorFrom(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, creds)
}

func (s *Server) handleDecideApplication(w http.ResponseWriter, r *http.Request) {
	var in app.DecisionInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	s.simple(w, r, s.svc.DecideApplication(r.Context(), actorFrom(r), r.PathValue("id"), in))
}

func (s *Server) handleUpdateWash(w http.ResponseWriter, r *http.Request) {
	var in app.WashProfileInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	s.simple(w, r, s.svc.UpdateWashProfile(r.Context(), actorFrom(r), r.PathValue("id"), in))
}

func (s *Server) handleRemoveCover(w http.ResponseWriter, r *http.Request) {
	s.simple(w, r, s.svc.RemoveWashCover(r.Context(), actorFrom(r), r.PathValue("id")))
}

func (s *Server) handleAddService(w http.ResponseWriter, r *http.Request) {
	var in app.ServiceInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	svc, err := s.svc.AddService(r.Context(), actorFrom(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, svc)
}

func (s *Server) handleUpdateService(w http.ResponseWriter, r *http.Request) {
	var in app.ServiceInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	s.simple(w, r, s.svc.UpdateService(r.Context(), actorFrom(r), r.PathValue("id"), in))
}

func (s *Server) handleAddEmployee(w http.ResponseWriter, r *http.Request) {
	var in app.EmployeeInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	emp, err := s.svc.AddEmployee(r.Context(), actorFrom(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, emp)
}

func (s *Server) handleEmployeeActive(w http.ResponseWriter, r *http.Request) {
	var in struct{ Active bool }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	s.simple(w, r, s.svc.SetEmployeeActive(r.Context(), actorFrom(r), r.PathValue("id"), in.Active))
}

func (s *Server) handleLoyaltyRules(w http.ResponseWriter, r *http.Request) {
	var in struct {
		domain.LoyaltyRules
		// Только приложения до 1.4: цена абонемента «10 базовых моек».
		LegacyPrice *int `json:"subscriptionPrice"`
	}
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	s.simple(w, r, s.svc.UpdateLoyaltyRules(r.Context(), actorFrom(r), in.LoyaltyRules, in.LegacyPrice))
}

func (s *Server) handleSavePlan(w http.ResponseWriter, r *http.Request) {
	var in app.PlanInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	plan, err := s.svc.SavePlan(r.Context(), actorFrom(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) handleAdminUpdateWash(w http.ResponseWriter, r *http.Request) {
	var in app.AdminWashInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	s.simple(w, r, s.svc.AdminUpdateWash(r.Context(), actorFrom(r), r.PathValue("id"), in))
}

func (s *Server) handleUpdateApplication(w http.ResponseWriter, r *http.Request) {
	var in app.ApplicationEdit
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	s.simple(w, r, s.svc.UpdateApplication(r.Context(), actorFrom(r), r.PathValue("id"), in))
}

func (s *Server) handleSubmitReview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Rating int
		Text   string
	}
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	review, err := s.svc.SubmitReview(r.Context(), actorFrom(r), r.PathValue("id"), in.Rating, in.Text)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, review)
}

func (s *Server) handleArrival(w http.ResponseWriter, r *http.Request) {
	var in struct{ Arrived bool }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	appt, err := s.svc.SetArrival(r.Context(), actorFrom(r), r.PathValue("id"), in.Arrived)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, appt)
}

func (s *Server) handleWalkIn(w http.ResponseWriter, r *http.Request) {
	var in app.WalkInInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	visit, err := s.svc.CompleteWalkIn(r.Context(), actorFrom(r), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, visit)
}

func (s *Server) handleClientCard(w http.ResponseWriter, r *http.Request) {
	card, err := s.svc.ClientCard(r.Context(), actorFrom(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, card)
}

// handleClientPass — сегодняшний личный QR клиента (одинаковый в Android и вебе).
func (s *Server) handleClientPass(w http.ResponseWriter, r *http.Request) {
	pass, err := s.svc.ClientPass(r.Context(), actorFrom(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, pass)
}

// handleResolveClientPass — карточка клиента по отсканированному личному QR. Код передаётся в теле, а не в URL,
// чтобы не попадать в журналы прокси.
func (s *Server) handleResolveClientPass(w http.ResponseWriter, r *http.Request) {
	var in struct{ Code string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	card, err := s.svc.ResolveClientPass(r.Context(), actorFrom(r), in.Code)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, card)
}

func (s *Server) handlePublishWash(w http.ResponseWriter, r *http.Request) {
	var in struct{ Published bool }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	s.simple(w, r, s.svc.SetWashPublished(r.Context(), actorFrom(r), r.PathValue("id"), in.Published))
}

func (s *Server) handleResolveComplaint(w http.ResponseWriter, r *http.Request) {
	s.simple(w, r, s.svc.ResolveComplaint(r.Context(), actorFrom(r), r.PathValue("id")))
}

func (s *Server) handleReviews(w http.ResponseWriter, r *http.Request) {
	reviews, err := s.svc.Reviews(r.Context(), actorFrom(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, reviews)
}

func (s *Server) handleOwnerReviews(w http.ResponseWriter, r *http.Request) {
	reviews, err := s.svc.OwnerReviews(r.Context(), actorFrom(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, reviews)
}

func (s *Server) handleReplyReview(w http.ResponseWriter, r *http.Request) {
	var in struct{ Text string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	review, err := s.svc.ReplyReview(r.Context(), actorFrom(r), r.PathValue("id"), in.Text)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, review)
}

func (s *Server) handleExportCSV(w http.ResponseWriter, r *http.Request) {
	started := false
	err := s.svc.ExportOperationsCSV(r.Context(), actorFrom(r), w, func() {
		started = true
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
	})
	if err != nil && !started {
		s.fail(w, r, err)
	} else if err != nil {
		// Заголовки уже ушли: обрыв видно по неполному файлу, причину — в логе.
		s.log.Error("csv export", "route", r.Pattern, "err", err)
	}
}

func (s *Server) handleOperationsHistory(w http.ResponseWriter, r *http.Request) {
	before, limit := historyParams(r)
	page, err := s.svc.OperationsHistory(r.Context(), actorFrom(r), before, limit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleAppointmentsHistory(w http.ResponseWriter, r *http.Request) {
	before, limit := historyParams(r)
	page, err := s.svc.AppointmentsHistory(r.Context(), actorFrom(r), before, limit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func historyParams(r *http.Request) (before int64, limit int) {
	before, _ = strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	return before, limit
}

func (s *Server) handleActivateNetwork(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	network, err := s.svc.ActivateNetwork(r.Context(), actorFrom(r), in.Name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, network)
}

func (s *Server) handleNetworkInvoices(w http.ResponseWriter, r *http.Request) {
	invoices, err := s.svc.NetworkInvoices(r.Context(), actorFrom(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, invoices)
}

func (s *Server) handleCreateNetworkInvoice(w http.ResponseWriter, r *http.Request) {
	var in struct{ Period domain.NetworkPeriod }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	invoice, err := s.svc.CreateNetworkInvoice(r.Context(), actorFrom(r), in.Period)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, invoice)
}

func (s *Server) handleNetworkInvoicePaid(w http.ResponseWriter, r *http.Request) {
	invoice, err := s.svc.MarkNetworkInvoicePaid(r.Context(), actorFrom(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, invoice)
}

func (s *Server) handleStartPayment(w http.ResponseWriter, r *http.Request) {
	var in app.PaymentInput
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := s.svc.StartPayment(r.Context(), actorFrom(r), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) handlePaymentStatus(w http.ResponseWriter, r *http.Request) {
	p, err := s.svc.PaymentStatus(r.Context(), actorFrom(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// handleYooKassaWebhook отвечает 200, только когда уведомление обработано; иначе ЮKassa повторит его.
func (s *Server) handleYooKassaWebhook(w http.ResponseWriter, r *http.Request) {
	var n payments.Notification
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&n); err != nil {
		writeError(w, domain.Invalid("Некорректное уведомление"))
		return
	}
	if err := s.svc.HandleYooKassaNotification(r.Context(), n); err != nil {
		s.log.Error("yookassa webhook", "event", n.Event, "err", err)
		writeError(w, err)
		return
	}
	ok(w)
}

var pageTemplate = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="ru"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>
body{margin:0;font-family:system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;background:#f4f6fb;color:#151a2d;display:flex;min-height:100vh;align-items:center;justify-content:center}
main{box-sizing:border-box;background:#fff;border-radius:24px;padding:28px 24px;max-width:380px;width:calc(100% - 32px);box-shadow:0 8px 30px rgba(21,26,45,.08)}
h1{font-size:22px;margin:0 0 8px}p{color:#5b6178;line-height:1.45;margin:0 0 16px}.sum{font-size:30px;font-weight:700;color:#151a2d;margin:8px 0 20px}
.badge{display:inline-block;background:#fff4d6;color:#7a5600;border-radius:999px;padding:4px 12px;font-size:13px;margin-bottom:12px}
button,a.btn{display:block;width:100%;box-sizing:border-box;border:0;border-radius:16px;padding:15px;font-size:16px;font-weight:600;text-align:center;text-decoration:none;cursor:pointer;margin-top:10px}
.primary{background:#2f5bff;color:#fff}.ghost{background:#eef1f8;color:#151a2d}
</style></head><body><main>
{{if .Test}}<span class="badge">Тестовый платёж — деньги не списываются</span>{{end}}
<h1>{{.Title}}</h1><p>{{.Text}}</p>
{{if .Amount}}<div class="sum">{{.Amount}} ₽</div>{{end}}
{{if .Test}}<form method="post"><button class="primary" name="action" value="succeed">Оплатить</button>
<button class="ghost" name="action" value="cancel">Отказаться</button></form>{{end}}
{{if .AppURL}}<a class="btn primary" href="{{.AppURL}}">Вернуться в приложение</a>{{end}}
</main></body></html>`))

type page struct {
	Title, Text string
	Amount      int
	Test        bool
	AppURL      template.URL
	// FormTarget — ещё один адрес, куда может привести отправка формы. Браузер проверяет form-action и для
	// переадресаций после POST: оплата из веба уходит с тестовой страницы в веб-приложение на другом домене.
	FormTarget string
}

func renderPage(w http.ResponseWriter, status int, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	formAction := "'self'"
	if p.FormTarget != "" {
		formAction += " " + p.FormTarget
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action "+formAction)
	w.WriteHeader(status)
	_ = pageTemplate.Execute(w, p)
}

// handleReturnPage — сюда провайдер возвращает после оплаты; кнопка открывает приложение, а оно само проверит статус.
func (s *Server) handleReturnPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	target, web, err := s.svc.ReturnTarget(r.Context(), id)
	if err != nil {
		renderPage(w, http.StatusNotFound, page{Title: "Платёж не найден", Text: "Вернитесь в приложение LanWash."})
		return
	}
	// Оплата из браузера: возвращаемся в веб-приложение, его страница сама проверит статус.
	if web {
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	renderPage(w, http.StatusOK, page{Title: "Возвращаемся в приложение", Text: "Статус оплаты обновится в приложении через несколько секунд.",
		AppURL: template.URL(target)})
}

func (s *Server) handleTestGatewayPage(w http.ResponseWriter, r *http.Request) {
	p, err := s.svc.TestGatewayPayment(r.Context(), r.PathValue("id"))
	if err != nil {
		renderPage(w, http.StatusNotFound, page{Title: "Платёж не найден", Text: "Вернитесь в приложение и попробуйте ещё раз."})
		return
	}
	if p.Status != string(payments.Pending) {
		s.handleReturnPage(w, r)
		return
	}
	renderPage(w, http.StatusOK, page{Title: "Оплата LanWash", Text: p.Description, Amount: p.Amount, Test: true,
		FormTarget: s.svc.WebReturnOrigin(*p)})
}

func (s *Server) handleTestGatewayAction(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.svc.TestGatewayPayment(r.Context(), id); err != nil {
		renderPage(w, http.StatusNotFound, page{Title: "Платёж не найден", Text: "Вернитесь в приложение и попробуйте ещё раз."})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	status := payments.Canceled
	if r.FormValue("action") == "succeed" {
		status = payments.Succeeded
	}
	if err := s.svc.ApplyPayment(r.Context(), id, status); err != nil {
		s.log.Error("test gateway", "payment", id, "err", err)
		renderPage(w, http.StatusInternalServerError, page{Title: "Не получилось", Text: internalMessage})
		return
	}
	http.Redirect(w, r, "/pay/return/"+id, http.StatusSeeOther)
}

func (s *Server) applicantKey(r *http.Request) string {
	if a := actorFrom(r); a != nil {
		return "user:" + a.User.ID
	}
	return s.clientIP(r)
}
