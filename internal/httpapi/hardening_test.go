package httpapi_test

// Тесты усиления: одноразовая выдача пароля владельца, ETag снимка, постраничная история,
// cookie-сессия веб-приложения с CSRF и неявки без глобального обслуживания в каждой мутации.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/mixelka75/lanwash-backend/internal/app"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

// do — запрос с произвольными заголовками и cookie; возвращает ответ (тело уже прочитано) и тело.
func (e *env) do(method, path string, body any, headers map[string]string, cookies ...*http.Cookie) (*http.Response, []byte) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, e.url+path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

// submitApplication подаёт и одобряет ещё одну заявку; возвращает её с claimToken.
func (e *env) submitApplication(admin, phone string) domain.WashApplication {
	e.t.Helper()
	var application domain.WashApplication
	e.must(http.MethodPost, "/v1/wash-applications", "", map[string]any{
		"contactName": "Вера Владелец", "phone": phone, "washName": "Блеск", "address": "Москва, ул. Тестовая, 2",
		"posts": 1, "logoMediaId": e.upload("logo", ""), "services": []map[string]any{
			{"name": "Экспресс", "price": 500, "durationMinutes": 30},
		}}, &application)
	e.must(http.MethodPost, "/v1/wash-applications/"+application.ID+"/decision", admin,
		map[string]any{"approve": true, "latitude": 55.7, "longitude": 37.6}, nil)
	return application
}

// Пароль владельца выдаётся один раз по claimToken; GET заявки и снимок администратора его не содержат;
// потерянный пароль администратор выдаёт заново, старые сессии владельца при этом закрываются.
func TestOwnerCredentialsIssuedOnce(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()

	claim := "/v1/wash-applications/" + w.applicationID + "/credentials"
	if code := e.call(http.MethodPost, claim, "", map[string]string{"claimToken": w.claimToken}, nil); code != http.StatusGone {
		t.Fatalf("second claim: HTTP %d", code)
	}
	for _, a := range e.snapshot(w.admin).WashApplications {
		if a.TemporaryPassword != "" {
			t.Fatalf("admin snapshot leaks temporary password: %+v", a)
		}
	}
	var found []domain.WashApplication
	e.must(http.MethodGet, "/v1/wash-applications?ids="+w.applicationID, "", nil, &found)
	if len(found) != 1 || found[0].CredentialsReady || found[0].TemporaryPassword != "" || found[0].ClaimToken != "" {
		t.Fatalf("lookup after claim: %+v", found)
	}

	// Неверный токен не выдаёт пароль и не сжигает выдачу; срок выдачи — 7 дней.
	second := e.submitApplication(w.admin, "+79000000012")
	path := "/v1/wash-applications/" + second.ID + "/credentials"
	if code := e.call(http.MethodPost, path, "", map[string]string{"claimToken": "wrong"}, nil); code != http.StatusGone {
		t.Fatalf("wrong token: HTTP %d", code)
	}
	if code := e.call(http.MethodPost, path, "", map[string]string{"claimToken": w.claimToken}, nil); code != http.StatusGone {
		t.Fatalf("token of another application: HTTP %d", code)
	}
	var creds app.Credentials
	e.must(http.MethodPost, path, "", map[string]string{"claimToken": second.ClaimToken}, &creds)
	if creds.Phone != "+79000000012" || creds.TemporaryPassword == "" {
		t.Fatalf("claim: %+v", creds)
	}
	third := e.submitApplication(w.admin, "+79000000013")
	e.clock.Add(domain.CredentialsTTL + 1)
	if code := e.call(http.MethodPost, "/v1/wash-applications/"+third.ID+"/credentials", "",
		map[string]string{"claimToken": third.ClaimToken}, nil); code != http.StatusGone {
		t.Fatalf("expired claim: HTTP %d", code)
	}

	// Повторная выдача — только администратору.
	reissue := "/v1/wash-applications/" + w.applicationID + "/temporary-password"
	if code := e.call(http.MethodPost, reissue, w.owner, nil, nil); code != http.StatusForbidden {
		t.Fatalf("owner reissue: HTTP %d", code)
	}
	e.must(http.MethodPost, reissue, w.admin, nil, &creds)
	if creds.Phone != "+79000000002" || creds.TemporaryPassword == "" {
		t.Fatalf("reissue: %+v", creds)
	}
	if code := e.call(http.MethodGet, "/v1/snapshot", w.owner, nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("old owner session after reissue: HTTP %d", code)
	}
	if snap := e.snapshot(e.login("business", "+79000000002", creds.TemporaryPassword)); len(snap.Washes) == 0 {
		t.Fatal("owner sees no washes after reissue")
	}
}

// Снимок с ETag: тот же снимок — 304 без тела, после изменения — новый ETag. Персональные ответы не кэшируются.
func TestSnapshotETag(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()

	resp, body := e.do(http.MethodGet, "/v1/snapshot", nil, bearer(w.client))
	etag := resp.Header.Get("ETag")
	if resp.StatusCode != http.StatusOK || etag == "" || len(body) == 0 {
		t.Fatalf("snapshot: HTTP %d, ETag %q", resp.StatusCode, etag)
	}
	for header, want := range map[string]string{"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff",
		"X-Frame-Options": "DENY", "Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'"} {
		if got := resp.Header.Get(header); got != want {
			t.Fatalf("%s = %q, want %q", header, got, want)
		}
	}
	for _, match := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		headers := bearer(w.client)
		headers["If-None-Match"] = match
		resp, body = e.do(http.MethodGet, "/v1/snapshot", nil, headers)
		if resp.StatusCode != http.StatusNotModified || len(body) != 0 || resp.Header.Get("ETag") != etag {
			t.Fatalf("If-None-Match %s: HTTP %d, %d bytes", match, resp.StatusCode, len(body))
		}
	}
	// Чужой ETag (другой пользователь — другой снимок) не подходит.
	headers := bearer(w.owner)
	headers["If-None-Match"] = etag
	if resp, _ = e.do(http.MethodGet, "/v1/snapshot", nil, headers); resp.StatusCode != http.StatusOK {
		t.Fatalf("owner with client ETag: HTTP %d", resp.StatusCode)
	}

	e.must(http.MethodPost, "/v1/cars", w.client, map[string]string{"brand": "Lada", "model": "Vesta", "plate": "e456kx", "region": "99"}, nil)
	headers = bearer(w.client)
	headers["If-None-Match"] = etag
	resp, _ = e.do(http.MethodGet, "/v1/snapshot", nil, headers)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("ETag") == etag {
		t.Fatalf("after change: HTTP %d, ETag %q", resp.StatusCode, resp.Header.Get("ETag"))
	}
}

// История листается страницами без пропусков и повторов, в том числе когда у нескольких записей одно время.
func TestHistoryPages(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()

	for i, hour := range []int{12, 14, 16} {
		appt := e.book(w, hour, []string{w.baseService}, 0)
		e.must(http.MethodPost, "/v1/appointments/"+appt.ID+"/complete", w.employee, map[string]any{"paymentChannel": "CASH"}, nil)
		e.clock.Add(int64(10+i) * 60_000)
	}
	e.book(w, 18, []string{w.baseService}, 0)

	client := e.snapshot(w.client)
	for _, tc := range []struct {
		path, token string
		want        int
	}{
		{"/v1/history/operations", w.client, len(client.Operations)},
		{"/v1/history/operations", w.owner, len(e.snapshot(w.owner).Operations)},
		{"/v1/history/appointments", w.client, len(client.Appointments)},
		{"/v1/history/appointments", w.owner, 4},
		{"/v1/history/appointments", w.employee, 4},
	} {
		seen := map[string]bool{}
		before := int64(0)
		var last int64 = 1 << 62
		for pages := 0; ; pages++ {
			if pages > 20 {
				t.Fatalf("%s: too many pages", tc.path)
			}
			q := "?limit=1"
			if before > 0 {
				q += "&before=" + strconv.FormatInt(before, 10)
			}
			var page struct {
				Items []struct {
					ID        string `json:"id"`
					CreatedAt int64  `json:"createdAt"`
					StartAt   int64  `json:"startAt"`
				} `json:"items"`
				Next *int64 `json:"next"`
			}
			e.must(http.MethodGet, tc.path+q, tc.token, nil, &page)
			for _, it := range page.Items {
				at := it.CreatedAt
				if strings.Contains(tc.path, "appointments") {
					at = it.StartAt
				}
				if seen[it.ID] || at > last {
					t.Fatalf("%s: duplicate or out of order %s", tc.path, it.ID)
				}
				seen[it.ID], last = true, at
			}
			if page.Next == nil {
				break
			}
			before = *page.Next
		}
		if len(seen) != tc.want || tc.want == 0 {
			t.Fatalf("%s as %s: got %d items, want %d", tc.path, tc.token[:4], len(seen), tc.want)
		}
	}
	if code := e.call(http.MethodGet, "/v1/history/operations", w.employee, nil, nil); code != http.StatusForbidden {
		t.Fatalf("employee operations history: HTTP %d", code)
	}
	if code := e.call(http.MethodGet, "/v1/history/operations", "", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous history: HTTP %d", code)
	}
}

// Веб-приложение входит с cookie: токена в ответе нет, cookie HttpOnly, изменения — только с X-CSRF-Token
// своей сессии; выход стирает cookie и закрывает сессию. Вход по Bearer работает как раньше.
func TestCookieSessionCSRF(t *testing.T) {
	e := setup(t, testGateway)
	e.onboard()

	login := func() (*http.Cookie, string) {
		resp, body := e.do(http.MethodPost, "/v1/auth/login", map[string]any{"app": "client", "phone": "+79000000004",
			"password": "Client2026pass", "cookie": true}, nil)
		var res app.LoginResult
		_ = json.Unmarshal(body, &res)
		if resp.StatusCode != http.StatusOK || res.Token != "" || res.CSRFToken == "" || res.User == nil {
			t.Fatalf("cookie login: HTTP %d %s", resp.StatusCode, body)
		}
		for _, c := range resp.Cookies() {
			if c.Name == "lw_session" {
				if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/v1/" || c.MaxAge <= 0 {
					t.Fatalf("cookie attributes: %+v", c)
				}
				return c, res.CSRFToken
			}
		}
		t.Fatal("no session cookie")
		return nil, ""
	}
	cookie, csrf := login()

	if resp, _ := e.do(http.MethodGet, "/v1/snapshot", nil, nil, cookie); resp.StatusCode != http.StatusOK {
		t.Fatalf("snapshot by cookie: HTTP %d", resp.StatusCode)
	}
	resp, body := e.do(http.MethodGet, "/v1/session", nil, nil, cookie)
	var session app.LoginResult
	_ = json.Unmarshal(body, &session)
	if resp.StatusCode != http.StatusOK || session.CSRFToken != csrf || session.Token != "" {
		t.Fatalf("session: HTTP %d %s", resp.StatusCode, body)
	}

	car := map[string]string{"brand": "Kia", "model": "Ceed", "plate": "o789xm", "region": "50"}
	otherCookie, otherCSRF := login()
	for name, headers := range map[string]map[string]string{
		"no token":            nil,
		"wrong token":         {"X-CSRF-Token": "x" + csrf},
		"other session token": {"X-CSRF-Token": otherCSRF},
	} {
		if resp, _ := e.do(http.MethodPost, "/v1/cars", car, headers, cookie); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s: HTTP %d", name, resp.StatusCode)
		}
	}
	if resp, body := e.do(http.MethodPost, "/v1/cars", car, map[string]string{"X-CSRF-Token": csrf}, cookie); resp.StatusCode >= 300 {
		t.Fatalf("with CSRF: HTTP %d %s", resp.StatusCode, body)
	}

	// Выход: cookie стирается, сессия закрыта; вторая сессия жива.
	resp, _ = e.do(http.MethodPost, "/v1/auth/logout", nil, map[string]string{"X-CSRF-Token": csrf}, cookie)
	cleared := false
	for _, c := range resp.Cookies() {
		cleared = cleared || (c.Name == "lw_session" && c.MaxAge < 0)
	}
	if resp.StatusCode >= 300 || !cleared {
		t.Fatalf("logout: HTTP %d, cleared %v", resp.StatusCode, cleared)
	}
	if resp, _ := e.do(http.MethodGet, "/v1/snapshot", nil, nil, cookie); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("snapshot after logout: HTTP %d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, "/v1/snapshot", nil, nil, otherCookie); resp.StatusCode != http.StatusOK {
		t.Fatalf("other session after logout: HTTP %d", resp.StatusCode)
	}
}

// Неявка отменяется в момент мутации того же клиента, без фонового обслуживания всей базы.
func TestNoShowCancelledByOwnMutation(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()

	late := e.book(w, 12, []string{w.baseService}, 0)
	e.clock.Store(domain.AtHour(start, 12) + 25*60_000)
	e.book(w, 15, []string{w.baseService}, 0)
	for _, a := range e.snapshot(w.client).Appointments {
		if a.ID == late.ID && (a.Status != domain.StatusCancelled || a.CancelReason != domain.CancelNoShow) {
			t.Fatalf("late booking: %+v", a)
		}
	}
}

func (e *env) uploadStatus(kind, token string) int {
	e.t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("kind", kind)
	part, _ := w.CreateFormFile("file", "photo.png")
	_, _ = part.Write([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00"))
	_ = w.Close()
	headers := map[string]string{"Content-Type": w.FormDataContentType()}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	req, _ := http.NewRequest(http.MethodPost, e.url+"/v1/media", &buf)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// Очистка медиа удаляет только загрузки без ссылок; логотип мойки и фото чека остаются.
// Дневная квота загрузок пользователя — 100 фото.
func TestMediaCleanupAndQuota(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()

	var wash domain.Wash
	for _, it := range e.snapshot(w.owner).Washes {
		wash = it
	}
	if wash.LogoPath == nil || !strings.HasPrefix(*wash.LogoPath, "media:") {
		t.Fatalf("wash logo: %v", wash.LogoPath)
	}
	logo := strings.TrimPrefix(*wash.LogoPath, "media:")
	photo := e.upload("receipt", w.client)
	var claim domain.ReceiptClaim
	e.must(http.MethodPost, "/v1/receipts", w.client, map[string]any{"washId": w.washID, "amount": 500, "photoMediaId": photo}, &claim)
	abandoned := e.upload("logo", "")
	fresh := e.upload("logo", "")

	e.clock.Add(2 * domain.DayMillis)
	if code := e.uploadStatus("logo", ""); code != http.StatusCreated {
		t.Fatalf("upload: HTTP %d", code)
	}
	recent := e.upload("logo", "")
	if err := e.svc.Maintain(context.Background()); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int{logo: http.StatusOK, photo: http.StatusOK, abandoned: http.StatusNotFound,
		fresh: http.StatusNotFound, recent: http.StatusOK} {
		if code := e.call(http.MethodGet, "/v1/media/"+id, w.client, nil, nil); code != want {
			t.Fatalf("media %s: HTTP %d, want %d", id, code, want)
		}
	}

	for i := 1; i < 100; i++ { // одно фото чека клиент уже загрузил, но двое суток назад — оно не в счёт
		if code := e.uploadStatus("receipt", w.client); code != http.StatusCreated {
			t.Fatalf("upload %d: HTTP %d", i, code)
		}
	}
	if code := e.uploadStatus("receipt", w.client); code != http.StatusCreated {
		t.Fatalf("upload 100: HTTP %d", code)
	}
	if code := e.uploadStatus("receipt", w.client); code != http.StatusTooManyRequests {
		t.Fatalf("upload over quota: HTTP %d", code)
	}
}

// Личный QR клиента для кассы: один код на сутки для всех устройств аккаунта, вчерашний принимается 15 минут
// после полуночи, смена пароля выпускает новый код. Постоянный QR из 1.4 отклоняется, когда LegacyClientQR выключен.
func TestClientPass(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	resolve := func(code string) int {
		return e.call(http.MethodPost, "/v1/client-passes/resolve", w.employee, map[string]string{"code": code}, nil)
	}

	var pass, again app.ClientPass
	e.must(http.MethodGet, "/v1/me/client-pass", w.client, nil, &pass)
	second := e.login("client", "+79000000004", "Client2026pass") // второе устройство того же аккаунта
	e.must(http.MethodGet, "/v1/me/client-pass", second, nil, &again)
	if pass.Code == "" || pass != again || !strings.HasPrefix(pass.Code, "lanwash:pass:") ||
		pass.ValidUntil != domain.StartOfDay(start)+domain.DayMillis {
		t.Fatalf("pass: %+v / %+v", pass, again)
	}
	if code := resolve(pass.Code); code != http.StatusOK {
		t.Fatalf("resolve: HTTP %d", code)
	}
	for name, code := range map[string]string{
		"tampered":  pass.Code[:len(pass.Code)-2] + "AA",
		"other day": strings.Replace(pass.Code, ".20261102.", ".20261103.", 1),
		"garbage":   "lanwash:pass:x",
		"empty":     "",
	} {
		if got := resolve(code); got != http.StatusGone {
			t.Fatalf("%s: HTTP %d", name, got)
		}
	}
	for _, token := range []string{w.client, w.owner, w.admin} {
		if code := e.call(http.MethodPost, "/v1/client-passes/resolve", token, map[string]string{"code": pass.Code}, nil); code != http.StatusForbidden {
			t.Fatalf("resolve by non-cashier: HTTP %d", code)
		}
	}
	if code := e.call(http.MethodGet, "/v1/me/client-pass", w.employee, nil, nil); code != http.StatusForbidden {
		t.Fatalf("pass for employee: HTTP %d", code)
	}

	// Полночь: вчерашний код работает 15 минут, затем только новый.
	e.clock.Store(domain.StartOfDay(start) + domain.DayMillis + 10*60_000)
	if code := resolve(pass.Code); code != http.StatusOK {
		t.Fatalf("yesterday's code within grace: HTTP %d", code)
	}
	e.clock.Add(6 * 60_000)
	if code := resolve(pass.Code); code != http.StatusGone {
		t.Fatalf("yesterday's code after grace: HTTP %d", code)
	}
	e.must(http.MethodGet, "/v1/me/client-pass", w.client, nil, &again)
	if again.Code == pass.Code || resolve(again.Code) != http.StatusOK {
		t.Fatalf("new day pass: %+v", again)
	}

	// Смена пароля: сегодняшний код перестаёт действовать.
	e.must(http.MethodPost, "/v1/me/password", w.client, map[string]string{"currentPassword": "Client2026pass",
		"newPassword": "Client2027pass"}, nil)
	if code := resolve(again.Code); code != http.StatusGone {
		t.Fatalf("pass after password change: HTTP %d", code)
	}
	client := e.login("client", "+79000000004", "Client2027pass")
	e.must(http.MethodGet, "/v1/me/client-pass", client, nil, &pass)
	if resolve(pass.Code) != http.StatusOK {
		t.Fatal("pass after password change not accepted")
	}

	// Постоянный QR из 1.4 выключен: ни карточки, ни визита по clientId.
	clientID := e.snapshot(client).Users[0].ID
	if code := e.call(http.MethodGet, "/v1/clients/"+clientID, w.employee, nil, nil); code != http.StatusGone {
		t.Fatalf("legacy card: HTTP %d", code)
	}
	if code := e.call(http.MethodPost, "/v1/walk-ins", w.employee, map[string]any{"clientId": clientID,
		"serviceIds": []string{w.baseService}, "paymentChannel": "CASH"}, nil); code != http.StatusGone {
		t.Fatalf("legacy walk-in: HTTP %d", code)
	}
}

// Пока LegacyClientQR включён, приложения 1.4 работают по-старому.
func TestLegacyClientQR(t *testing.T) {
	e := setupWith(t, testGateway, app.Config{LegacyClientQR: true})
	w := e.onboard()
	clientID := e.snapshot(w.client).Users[0].ID
	var card app.ClientCard
	e.must(http.MethodGet, "/v1/clients/"+clientID, w.employee, nil, &card)
	var visit domain.Appointment
	e.must(http.MethodPost, "/v1/walk-ins", w.employee, map[string]any{"clientId": clientID,
		"serviceIds": []string{w.baseService}, "paymentChannel": "CASH"}, &visit)
	if len(card.Users) != 1 || !visit.WalkIn || visit.UserID != clientID {
		t.Fatalf("legacy: %+v %+v", card, visit)
	}
}
