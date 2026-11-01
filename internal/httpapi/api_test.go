package httpapi_test

// Интеграционные тесты против настоящего PostgreSQL. Нужен TEST_DATABASE_URL, иначе тесты пропускаются.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mixelka75/lanwash-backend/internal/app"
	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
	"github.com/mixelka75/lanwash-backend/internal/httpapi"
	"github.com/mixelka75/lanwash-backend/internal/media"
)

type env struct {
	t     *testing.T
	url   string
	svc   *app.Service
	clock *atomic.Int64
}

// 10:00 по Москве — записи на сегодня можно создать на 12:00 и подтвердить.
var start = time.Date(2026, 11, 2, 10, 0, 0, 0, domain.Zone).UnixMilli()

func setup(t *testing.T) *env {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL не задан")
	}
	ctx := context.Background()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	schema := "t_" + hex.EncodeToString(b)
	adminPool, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adminPool.Exec(ctx, "create schema "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), "drop schema "+schema+" cascade")
		adminPool.Close()
	})
	u, _ := url.Parse(base)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	pool, err := db.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	box, _ := auth.NewBox(strings.Repeat("s", 32))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := &env{t: t, clock: &atomic.Int64{}}
	e.clock.Store(start)
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	e.url = srv.URL
	e.svc = app.New(pool, box, &media.Store{Dir: t.TempDir()}, app.Config{}, log)
	e.svc.Now = e.clock.Load
	handler = httpapi.New(e.svc, httpapi.Config{}, log)
	return e
}

// call отправляет JSON и декодирует ответ в out; возвращает HTTP-код.
func (e *env) call(method, path, token string, body, out any) int {
	e.t.Helper()
	code, _ := e.send(method, path, token, body, out)
	return code
}

func (e *env) send(method, path, token string, body, out any) (int, string) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, e.url+path, reader)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(raw, out); err != nil {
			e.t.Fatalf("%s %s: %v: %s", method, path, err, raw)
		}
	}
	return resp.StatusCode, string(raw)
}

func (e *env) must(method, path, token string, body, out any) {
	e.t.Helper()
	if code, raw := e.send(method, path, token, body, out); code >= 300 {
		e.t.Fatalf("%s %s: HTTP %d: %s", method, path, code, raw)
	}
}

func (e *env) upload(kind, token string) string {
	e.t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("kind", kind)
	part, _ := w.CreateFormFile("file", "photo.png")
	// Минимальный PNG: сигнатура и заголовок достаточно для определения типа.
	_, _ = part.Write([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00"))
	_ = w.Close()
	req, _ := http.NewRequest(http.MethodPost, e.url+"/v1/media", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("upload: %v %v", err, resp.Status)
	}
	defer resp.Body.Close()
	var out struct{ ID string }
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out.ID
}

func (e *env) login(appName, phone, password string) string {
	e.t.Helper()
	var res app.LoginResult
	e.must(http.MethodPost, "/v1/auth/login", "", map[string]string{"app": appName, "phone": phone, "password": password}, &res)
	if res.Token == "" {
		e.t.Fatalf("login %s: no token", phone)
	}
	return res.Token
}

func (e *env) snapshot(token string) domain.Snapshot {
	e.t.Helper()
	var snap domain.Snapshot
	e.must(http.MethodGet, "/v1/snapshot", token, nil, &snap)
	return snap
}

type world struct {
	admin, owner, employee, client string
	washID, baseService, extra     string
	ownerID, carID                 string
}

// onboard проходит путь от заявки до первого клиента: заявка без входа → одобрение админом →
// владелец по временному паролю → сотрудник → регистрация клиента и его автомобиль.
func (e *env) onboard() world {
	var w world
	if _, err := e.svc.CreateAdmin(context.Background(), "Админ", "+79000000001", "Admin2026pass"); err != nil {
		e.t.Fatal(err)
	}
	w.admin = e.login("business", "+79000000001", "Admin2026pass")

	logo := e.upload("logo", "")
	var application domain.WashApplication
	e.must(http.MethodPost, "/v1/wash-applications", "", map[string]any{
		"contactName": "Пётр Владелец", "phone": "8 (900) 000-00-02", "washName": "Чистый кузов", "address": "Москва, ул. Тестовая, 1",
		"posts": 2, "logoMediaId": logo, "services": []map[string]any{
			{"name": "Комплексная", "price": 700, "durationMinutes": 60},
			{"name": "Чернение шин", "price": 200, "extra": true},
		}}, &application)
	lat, lon := 55.75, 37.62
	e.must(http.MethodPost, "/v1/wash-applications/"+application.ID+"/decision", w.admin,
		map[string]any{"approve": true, "latitude": lat, "longitude": lon}, nil)

	var found []domain.WashApplication
	e.must(http.MethodGet, "/v1/wash-applications?ids="+application.ID, "", nil, &found)
	if len(found) != 1 || found[0].Status != domain.ApplicationApproved || found[0].TemporaryPassword == "" {
		e.t.Fatalf("lookup: %+v", found)
	}
	w.owner = e.login("business", "+79000000002", found[0].TemporaryPassword)
	owner := e.snapshot(w.owner)
	w.washID, w.ownerID = *found[0].WashID, owner.Users[0].Owner()
	for _, svc := range owner.Services {
		if svc.Extra {
			w.extra = svc.ID
		} else {
			w.baseService = svc.ID
		}
	}
	e.must(http.MethodPut, "/v1/loyalty-rules", w.owner, map[string]int{"cashbackPercent": 10, "maxSpendPercent": 30,
		"validityDays": 90, "subscriptionPrice": 3000}, nil)
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/employees", w.owner, map[string]string{"name": "Ирина Кассир",
		"position": "Кассир", "phone": "+79000000003", "temporaryPassword": "Kassa2026pass"}, nil)
	w.employee = e.login("business", "+79000000003", "Kassa2026pass")

	var reg app.LoginResult
	e.must(http.MethodPost, "/v1/auth/register", "", map[string]string{"app": "client", "name": "Анна Клиент",
		"phone": "+79000000004", "password": "Client2026pass"}, &reg)
	w.client = reg.Token
	var car domain.Car
	e.must(http.MethodPost, "/v1/cars", w.client, map[string]string{"brand": "Kia", "model": "Rio", "plate": "a123bc", "region": "77"}, &car)
	w.carID = car.ID
	return w
}

func (e *env) book(w world, hour int, services []string, bonus int) domain.Appointment {
	e.t.Helper()
	var appt domain.Appointment
	e.must(http.MethodPost, "/v1/appointments", w.client, map[string]any{"washId": w.washID, "carId": w.carID,
		"serviceIds": services, "startAt": domain.AtHour(start, hour), "bonusSpend": bonus}, &appt)
	return appt
}

// Основной сценарий: запись → кассир подтверждает → кешбэк; затем списание бонусов и чек с фото.
func TestVisitEarnsAndSpendsBonuses(t *testing.T) {
	e := setup(t)
	w := e.onboard()

	first := e.book(w, 12, []string{w.baseService, w.extra}, 0)
	if first.Total != 900 || first.Post != 1 {
		t.Fatalf("booking: %+v", first)
	}
	staff := e.snapshot(w.employee)
	if len(staff.Appointments) != 1 || len(staff.Users) != 2 {
		t.Fatalf("employee sees %d appointments, %d users", len(staff.Appointments), len(staff.Users))
	}
	quote := domain.PaymentQuote{MoneyPaid: 900, Cashback: 90}
	e.must(http.MethodPost, "/v1/appointments/"+first.ID+"/complete", w.employee,
		map[string]any{"paymentChannel": "CASH", "expectedQuote": quote}, nil)

	client := e.snapshot(w.client)
	if got := domain.WalletBalance(client.BonusLots, client.Users[0].ID, w.ownerID, e.clock.Load()); got != 90 {
		t.Fatalf("cashback balance = %d", got)
	}

	second := e.book(w, 14, []string{w.baseService}, 90)
	e.must(http.MethodPost, "/v1/appointments/"+second.ID+"/complete", w.employee,
		map[string]any{"paymentChannel": "CASHIER_CARD", "expectedMoneyPaid": 610}, nil)

	photo := e.upload("receipt", w.client)
	var claim domain.ReceiptClaim
	e.must(http.MethodPost, "/v1/receipts", w.client, map[string]any{"washId": w.washID, "amount": 500, "photoMediaId": photo}, &claim)
	e.must(http.MethodPost, "/v1/receipts/"+claim.ID+"/decision", w.employee, map[string]bool{"approve": true}, nil)

	client = e.snapshot(w.client)
	// 90 начислено, 90 списано, 61 за вторую мойку и 50 за чек.
	if got := domain.WalletBalance(client.BonusLots, client.Users[0].ID, w.ownerID, e.clock.Load()); got != 111 {
		t.Fatalf("balance after spend and receipt = %d", got)
	}
	var csv string
	req, _ := http.NewRequest(http.MethodGet, e.url+"/v1/operations.csv", nil)
	req.Header.Set("Authorization", "Bearer "+w.owner)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		csv = string(raw)
	}
	if strings.Count(csv, "\n") != 8 { // заголовок + 7 операций
		t.Fatalf("csv:\n%s", csv)
	}
}

// Абонемент продаёт кассир после личного QR, затем клиент использует его при записи.
func TestSubscriptionPurchaseAndUse(t *testing.T) {
	e := setup(t)
	w := e.onboard()
	clientSnapshot := e.snapshot(w.client)
	clientID := clientSnapshot.Users[0].ID
	planID := clientSnapshot.Plans[0].ID
	input := map[string]any{"clientId": clientID, "planId": planID, "requestId": "subscription-test-sale", "paymentChannel": "CASH"}
	if code := e.call(http.MethodPost, "/v1/subscriptions/activate", w.client, input, nil); code != http.StatusForbidden {
		t.Fatalf("client activated subscription: HTTP %d", code)
	}
	var sub domain.Subscription
	e.must(http.MethodPost, "/v1/subscriptions/activate", w.employee, input, &sub)
	var repeated domain.Subscription
	e.must(http.MethodPost, "/v1/subscriptions/activate", w.employee, input, &repeated)
	if repeated.ID != sub.ID || len(e.snapshot(w.client).Subscriptions) != 1 {
		t.Fatalf("duplicate manual sale: %+v %+v", sub, repeated)
	}

	appt := e.book(w, 12, []string{w.baseService}, 0)
	e.must(http.MethodPost, "/v1/appointments/"+appt.ID+"/subscription", w.client, map[string]string{"subscriptionId": sub.ID}, nil)
	e.must(http.MethodPost, "/v1/appointments/"+appt.ID+"/complete", w.employee, map[string]any{"expectedMoneyPaid": 0}, nil)
	client := e.snapshot(w.client)
	if len(client.Subscriptions) != 1 || client.Subscriptions[0].RemainingVisits != 9 {
		t.Fatalf("subscriptions: %+v", client.Subscriptions)
	}
}

// Права: чужие роли и приложения отсекаются, чужие данные не видны, отключённый сотрудник теряет доступ.
func TestAccessControl(t *testing.T) {
	e := setup(t)
	w := e.onboard()
	appt := e.book(w, 12, []string{w.baseService}, 0)

	if code := e.call(http.MethodPost, "/v1/appointments/"+appt.ID+"/complete", w.client, map[string]string{"paymentChannel": "CASH"}, nil); code != http.StatusForbidden {
		t.Fatalf("client completed own visit: HTTP %d", code)
	}
	if code := e.call(http.MethodPost, "/v1/auth/login", "", map[string]string{"app": "client", "phone": "+79000000002",
		"password": "wrong"}, nil); code != http.StatusUnauthorized {
		t.Fatalf("bad password: HTTP %d", code)
	}
	var reg app.LoginResult
	e.must(http.MethodPost, "/v1/auth/register", "", map[string]string{"app": "client", "name": "Борис",
		"phone": "+79000000005", "password": "Other2026pass"}, &reg)
	other := e.snapshot(reg.Token)
	for _, a := range other.Appointments {
		if a.UserID != "" || a.CarPlate != "" {
			t.Fatalf("foreign appointment leaked: %+v", a)
		}
	}
	if len(other.Appointments) != 1 {
		t.Fatalf("busy slots: %d", len(other.Appointments))
	}
	employees := e.snapshot(w.owner).Employees
	e.must(http.MethodPost, "/v1/employees/"+employees[0].ID+"/active", w.owner, map[string]bool{"active": false}, nil)
	if code := e.call(http.MethodGet, "/v1/snapshot", w.employee, nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("disabled employee: HTTP %d", code)
	}
}

// Заезд в бокс, неявка, запись на завтра, визит без записи, отзыв, свой абонемент и выданный пароль сотрудника.
func TestVisitFlowAndOwnerSettings(t *testing.T) {
	e := setup(t)
	w := e.onboard()
	ctx := context.Background()
	clientID := e.snapshot(w.client).Users[0].ID

	// Без отметки заезда запись отменяется через 20 минут после начала.
	late := e.book(w, 12, []string{w.baseService}, 0)
	e.clock.Store(domain.AtHour(start, 12) + 21*60_000)
	if err := e.svc.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	// С отметкой заезда запись ждёт оплаты сколько нужно.
	inBox := e.book(w, 14, []string{w.baseService}, 0)
	e.clock.Store(domain.AtHour(start, 14) + 5*60_000)
	e.must(http.MethodPost, "/v1/appointments/"+inBox.ID+"/arrival", w.employee, map[string]bool{"arrived": true}, nil)
	e.clock.Store(domain.AtHour(start, 14) + 50*60_000)
	if err := e.svc.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	// Запись на завтра можно провести сегодня, если клиент перепутал день.
	tomorrow := domain.Appointment{}
	e.must(http.MethodPost, "/v1/appointments", w.client, map[string]any{"washId": w.washID, "carId": w.carID,
		"serviceIds": []string{w.baseService}, "startAt": domain.AtHour(start+domain.DayMillis, 12)}, &tomorrow)
	e.must(http.MethodPost, "/v1/appointments/"+tomorrow.ID+"/complete", w.employee, map[string]any{"paymentChannel": "CASH"}, nil)
	client := e.snapshot(w.client)
	status := map[string]domain.Appointment{}
	for _, a := range client.Appointments {
		status[a.ID] = a
	}
	if a := status[late.ID]; a.Status != domain.StatusCancelled || a.CancelReason != domain.CancelNoShow {
		t.Fatalf("no-show: %+v", a)
	}
	if a := status[inBox.ID]; a.Status != domain.StatusExpected || a.ArrivedAt == nil {
		t.Fatalf("arrived: %+v", a)
	}
	if a := status[tomorrow.ID]; a.Status != domain.StatusCompleted {
		t.Fatalf("tomorrow's booking: %+v", a)
	}

	// Визит без записи по личному QR: кешбэк начисляется как за запись.
	var card app.ClientCard
	e.must(http.MethodGet, "/v1/clients/"+clientID, w.employee, nil, &card)
	if len(card.Users) != 1 || card.Users[0].Name != "Анна Клиент" {
		t.Fatalf("client card: %+v", card)
	}
	var visit domain.Appointment
	e.must(http.MethodPost, "/v1/walk-ins", w.employee, map[string]any{"clientId": clientID, "serviceIds": []string{w.baseService},
		"paymentChannel": "CASH"}, &visit)
	if !visit.WalkIn || visit.Status != domain.StatusCompleted || visit.Cashback != 70 {
		t.Fatalf("walk-in: %+v", visit)
	}

	// Отзыв — только после визита; свой отзыв приходит с userId, чужим его не видно.
	var review domain.Review
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/reviews", w.client, map[string]any{"rating": 5, "text": "Быстро и чисто"}, &review)
	var reviews []domain.Review
	e.must(http.MethodGet, "/v1/washes/"+w.washID+"/reviews", w.client, nil, &reviews)
	if len(reviews) != 1 || reviews[0].UserID == nil {
		t.Fatalf("own review: %+v", reviews)
	}
	e.must(http.MethodGet, "/v1/washes/"+w.washID+"/reviews", "", nil, &reviews)
	if reviews[0].UserID != nil {
		t.Fatalf("review author id leaked: %+v", reviews[0])
	}
	var stranger app.LoginResult
	e.must(http.MethodPost, "/v1/auth/register", "", map[string]string{"app": "client", "name": "Борис",
		"phone": "+79000000005", "password": "Other2026pass"}, &stranger)
	if code := e.call(http.MethodPost, "/v1/washes/"+w.washID+"/reviews", stranger.Token, map[string]any{"rating": 1}, nil); code != http.StatusBadRequest {
		t.Fatalf("review without visit: HTTP %d", code)
	}

	// Свой абонемент владельца: клиент покупает его по планId и получает его условия.
	var plan domain.SubscriptionPlan
	e.must(http.MethodPost, "/v1/subscription-plans", w.owner, map[string]any{"title": "5 комплексных", "visits": 5, "price": 2500,
		"validityDays": 60, "maxVisitTotal": 1000}, &plan)
	if got := len(e.snapshot(w.client).Plans); got != 2 { // ещё «10 базовых моек» из старой цены в правилах
		t.Fatalf("client sees %d plans", got)
	}
	var sub domain.Subscription
	e.must(http.MethodPost, "/v1/subscriptions/activate", w.employee, map[string]any{"clientId": clientID, "planId": plan.ID,
		"requestId": "subscription-custom-plan-sale", "paymentChannel": "CASHIER_CARD"}, &sub)
	subs := e.snapshot(w.client).Subscriptions
	if len(subs) != 1 || subs[0].TotalVisits != 5 || subs[0].MaxVisitTotal != 1000 || subs[0].Title != "5 комплексных" {
		t.Fatalf("plan purchase: %+v", subs)
	}

	// Пароль сотрудника придумывает сервер, владелец видит его, пока сотрудник не сменит пароль.
	var employee domain.Employee
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/employees", w.owner, map[string]string{"name": "Олег Оператор",
		"position": "Оператор", "phone": "+79000000006"}, &employee)
	if employee.TemporaryPassword == "" {
		t.Fatal("no temporary password")
	}
	token := e.login("business", "+79000000006", employee.TemporaryPassword)
	e.must(http.MethodPost, "/v1/me/password", token, map[string]string{"currentPassword": employee.TemporaryPassword,
		"newPassword": "Operator2026pass"}, nil)
	for _, emp := range e.snapshot(w.owner).Employees {
		if emp.ID == employee.ID && emp.TemporaryPassword != "" {
			t.Fatal("temporary password still shown after change")
		}
	}
}

func TestNetworkActivationIsFreeForOwner(t *testing.T) {
	e := setup(t)
	w := e.onboard()
	if code := e.call(http.MethodPost, "/v1/networks/activate", w.owner, map[string]string{"name": "Чистый город"}, nil); code != http.StatusBadRequest {
		t.Fatalf("network with one wash: HTTP %d", code)
	}
	var application domain.WashApplication
	e.must(http.MethodPost, "/v1/wash-applications", w.owner, map[string]any{
		"washName": "Чистый кузов · Второй", "address": "Москва, ул. Тестовая, 2", "posts": 2,
		"services": []map[string]any{{"name": "Комплексная", "price": 700, "durationMinutes": 60}}}, &application)
	lat, lon := 55.76, 37.63
	e.must(http.MethodPost, "/v1/wash-applications/"+application.ID+"/decision", w.admin,
		map[string]any{"approve": true, "latitude": lat, "longitude": lon}, nil)
	if code := e.call(http.MethodPost, "/v1/networks/activate", w.client, map[string]string{"name": "Чистый город"}, nil); code != http.StatusForbidden {
		t.Fatalf("client activated network: HTTP %d", code)
	}
	var network domain.WashNetwork
	e.must(http.MethodPost, "/v1/networks/activate", w.owner, map[string]string{"name": "Чистый город"}, &network)
	if !network.Active || network.Price != 0 || network.WashCount != 2 {
		t.Fatalf("network: %+v", network)
	}
}
