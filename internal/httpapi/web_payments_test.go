package httpapi_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mixelka75/lanwash-backend/internal/app"
)

// Платёж из веб-приложения (cookie-сессия) после оплаты возвращает в браузер на страницу платежа веб-приложения,
// платёж из Android (Bearer) — как раньше, на страницу сервера со ссылкой в приложение.
func TestWebPaymentReturnsToWebApp(t *testing.T) {
	e := setupWith(t, testGateway, app.Config{WebAppURL: "https://app.example.ru"})
	w := e.onboard()
	plan := e.plan(w)

	resp, body := e.do(http.MethodPost, "/v1/auth/login", map[string]any{"app": "client", "phone": "+79000000004",
		"password": "Client2026pass", "cookie": true}, nil)
	var login app.LoginResult
	_ = json.Unmarshal(body, &login)
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "lw_session" {
			cookie = c
		}
	}
	if cookie == nil || login.CSRFToken == "" {
		t.Fatalf("cookie login: HTTP %d %s", resp.StatusCode, body)
	}
	resp, body = e.do(http.MethodPost, "/v1/payments", map[string]string{"kind": "subscription", "planId": plan.ID},
		map[string]string{"X-CSRF-Token": login.CSRFToken}, cookie)
	var web app.Payment
	if err := json.Unmarshal(body, &web); err != nil || resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("web payment: HTTP %d %s", resp.StatusCode, body)
	}

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// Браузер проверяет form-action и для переадресации после POST: тестовая страница должна разрешать веб-приложение.
	testPage, err := noRedirect.Get(web.ConfirmationURL)
	if err != nil {
		t.Fatal(err)
	}
	testPage.Body.Close()
	if csp := testPage.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' https://app.example.ru") {
		t.Fatalf("test page CSP: %q", csp)
	}
	paid, err := noRedirect.PostForm(web.ConfirmationURL, url.Values{"action": {"succeed"}})
	if err != nil {
		t.Fatal(err)
	}
	paid.Body.Close()
	back, err := noRedirect.Get(e.url + paid.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	back.Body.Close()
	if back.StatusCode != http.StatusSeeOther || back.Header.Get("Location") != "https://app.example.ru/payments/"+web.ID {
		t.Fatalf("web return: HTTP %d → %q", back.StatusCode, back.Header.Get("Location"))
	}

	var android app.Payment
	e.must(http.MethodPost, "/v1/payments", w.client, map[string]string{"kind": "subscription", "planId": plan.ID}, &android)
	page, err := noRedirect.Get(e.url + "/pay/return/" + android.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer page.Body.Close()
	raw := new(strings.Builder)
	_, _ = io.Copy(raw, page.Body)
	if page.StatusCode != http.StatusOK || !strings.Contains(raw.String(), "ru.lanwash.app://payment/"+android.ID) {
		t.Fatalf("android return: HTTP %d", page.StatusCode)
	}
}
