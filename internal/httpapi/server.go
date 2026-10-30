package httpapi

import (
	"encoding/json"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/mixelka75/lanwash-backend/internal/app"
	"github.com/mixelka75/lanwash-backend/internal/domain"
	"github.com/mixelka75/lanwash-backend/internal/media"
	"github.com/mixelka75/lanwash-backend/internal/payments"
)

type Config struct {
	TrustProxy bool
	// CORSOrigins — origin сайтов, которым браузер разрешает вызывать API без токена (например, анкета мойки на лендинге).
	CORSOrigins []string
}

type Server struct {
	svc *app.Service
	cfg Config
	log *slog.Logger

	loginIP, loginPhone, register, anonymous, uploads *limiter
}

func New(svc *app.Service, cfg Config, log *slog.Logger) http.Handler {
	s := &Server{svc: svc, cfg: cfg, log: log,
		loginIP:    newLimiter(30, time.Minute),
		loginPhone: newLimiter(10, 15*time.Minute),
		register:   newLimiter(10, time.Hour),
		// Анкета мойки с сайта или из приложения: до 12 фото и сама заявка — запас на пару повторных попыток.
		anonymous: newLimiter(60, time.Hour),
		uploads:   newLimiter(120, time.Hour),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })

	mux.HandleFunc("POST /v1/auth/register", s.limit(s.register, s.handleRegister))
	mux.HandleFunc("POST /v1/auth/login", s.limit(s.loginIP, s.handleLogin))
	mux.HandleFunc("POST /v1/auth/logout", s.auth(s.handleLogout))
	mux.HandleFunc("GET /v1/snapshot", s.auth(s.handleSnapshot))
	mux.HandleFunc("PATCH /v1/me", s.auth(s.handleUpdateProfile))
	mux.HandleFunc("POST /v1/me/password", s.auth(s.handleChangePassword))

	mux.HandleFunc("POST /v1/cars", s.auth(s.handleAddCar))
	mux.HandleFunc("POST /v1/cars/{id}/default", s.auth(s.handleDefaultCar))
	mux.HandleFunc("DELETE /v1/cars/{id}", s.auth(s.handleDeleteCar))

	mux.HandleFunc("POST /v1/appointments", s.auth(s.handleCreateAppointment))
	mux.HandleFunc("POST /v1/appointments/{id}/cancel", s.auth(s.handleCancelAppointment))
	mux.HandleFunc("POST /v1/appointments/{id}/complete", s.auth(s.handleCompleteAppointment))
	mux.HandleFunc("POST /v1/appointments/{id}/subscription", s.auth(s.handleUseSubscription))
	mux.HandleFunc("POST /v1/appointments/{id}/arrival", s.auth(s.handleArrival))
	mux.HandleFunc("POST /v1/walk-ins", s.auth(s.handleWalkIn))
	mux.HandleFunc("GET /v1/clients/{id}", s.auth(s.handleClientCard))

	mux.HandleFunc("POST /v1/receipts", s.auth(s.handleSubmitReceipt))
	mux.HandleFunc("POST /v1/receipts/{id}/decision", s.auth(s.handleDecideReceipt))

	mux.HandleFunc("POST /v1/media", s.limit(s.uploads, s.optional(s.handleUpload)))
	mux.HandleFunc("GET /v1/media/{id}", s.optional(s.handleMedia))

	mux.HandleFunc("POST /v1/wash-applications", s.optional(s.handleSubmitApplication))
	mux.HandleFunc("GET /v1/wash-applications", s.handleLookupApplications)
	mux.HandleFunc("POST /v1/wash-applications/{id}/decision", s.auth(s.handleDecideApplication))
	mux.HandleFunc("PATCH /v1/wash-applications/{id}", s.auth(s.handleUpdateApplication))

	mux.HandleFunc("PATCH /v1/washes/{id}", s.auth(s.handleUpdateWash))
	mux.HandleFunc("DELETE /v1/washes/{id}/cover", s.auth(s.handleRemoveCover))
	mux.HandleFunc("POST /v1/washes/{id}/services", s.auth(s.handleAddService))
	mux.HandleFunc("PATCH /v1/services/{id}", s.auth(s.handleUpdateService))
	mux.HandleFunc("POST /v1/washes/{id}/employees", s.auth(s.handleAddEmployee))
	mux.HandleFunc("POST /v1/employees/{id}/active", s.auth(s.handleEmployeeActive))
	mux.HandleFunc("PUT /v1/loyalty-rules", s.auth(s.handleLoyaltyRules))
	mux.HandleFunc("POST /v1/subscription-plans", s.auth(s.handleSavePlan))
	mux.HandleFunc("PATCH /v1/subscription-plans/{id}", s.auth(s.handleSavePlan))
	mux.HandleFunc("PATCH /v1/admin/washes/{id}", s.auth(s.handleAdminUpdateWash))
	mux.HandleFunc("POST /v1/washes/{id}/published", s.auth(s.handlePublishWash))
	mux.HandleFunc("POST /v1/complaints/{id}/resolve", s.auth(s.handleResolveComplaint))
	mux.HandleFunc("GET /v1/washes/{id}/reviews", s.optional(s.handleReviews))
	mux.HandleFunc("POST /v1/washes/{id}/reviews", s.auth(s.handleSubmitReview))
	mux.HandleFunc("GET /v1/operations.csv", s.auth(s.handleExportCSV))

	mux.HandleFunc("POST /v1/payments", s.auth(s.handleStartPayment))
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
	var in struct{ App, Name, Phone, Password string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	res, err := s.svc.Register(r.Context(), app.App(in.App), in.Name, in.Phone, in.Password)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in struct{ App, Phone, Password, UserID string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.loginPhone.allow(domain.NormalizePhone(in.Phone)) {
		writeError(w, errTooMany)
		return
	}
	res, err := s.svc.Login(r.Context(), app.App(in.App), in.Phone, in.Password, in.UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.Logout(r.Context(), actorFrom(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	ok(w)
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	snap, err := s.svc.Snapshot(r.Context(), actorFrom(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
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
	if actorFrom(r) == nil && !s.anonymous.allow(s.clientIP(r)) {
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

func (s *Server) handleExportCSV(w http.ResponseWriter, r *http.Request) {
	text, err := s.svc.ExportOperationsCSV(r.Context(), actorFrom(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, text)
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
}

func renderPage(w http.ResponseWriter, status int, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'")
	w.WriteHeader(status)
	_ = pageTemplate.Execute(w, p)
}

// handleReturnPage — сюда провайдер возвращает после оплаты; кнопка открывает приложение, а оно само проверит статус.
func (s *Server) handleReturnPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.URL.Query().Get("platform") == "web" {
		http.Redirect(w, r, "https://app.lanwash.ru/payment/"+id, http.StatusSeeOther)
		return
	}
	scheme, err := s.svc.ReturnScheme(r.Context(), id)
	if err != nil {
		renderPage(w, http.StatusNotFound, page{Title: "Платёж не найден", Text: "Вернитесь в приложение LanWash."})
		return
	}
	renderPage(w, http.StatusOK, page{Title: "Возвращаемся в приложение", Text: "Статус оплаты обновится в приложении через несколько секунд.",
		AppURL: template.URL(scheme + "://payment/" + id)})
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
	renderPage(w, http.StatusOK, page{Title: "Оплата LanWash", Text: p.Description, Amount: p.Amount, Test: true})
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
	returnURL := "/pay/return/" + id
	if r.URL.Query().Get("platform") == "web" {
		returnURL += "?platform=web"
	}
	http.Redirect(w, r, returnURL, http.StatusSeeOther)
}
