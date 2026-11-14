// Package payments — платёжные провайдеры: ЮKassa и встроенный тестовый шлюз.
package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Status string

const (
	Pending   Status = "pending"
	Succeeded Status = "succeeded"
	Canceled  Status = "canceled"
)

type CreateRequest struct {
	PaymentID     string
	Amount        int // рубли
	Description   string
	ReturnURL     string
	CustomerPhone string // +7XXXXXXXXXX, для чека 54-ФЗ
}

type Created struct {
	ProviderID      string
	ConfirmationURL string
}

type Provider interface {
	Name() string
	Create(ctx context.Context, req CreateRequest) (Created, error)
	// Status запрашивает статус у провайдера. Тестовый шлюз хранит статус сам и возвращает ошибку.
	Status(ctx context.Context, providerID string) (Result, error)
}

// Result — статус платежа у провайдера и то, по чему его сверяют с платежом в базе:
// сумма в формате провайдера («1500.00»), валюта и наш id из metadata.
type Result struct {
	Status    Status
	Amount    string
	Currency  string
	PaymentID string
}

// Amount — сумма в рублях в формате провайдера: целые рубли с копейками «.00».
func Amount(rubles int) string { return fmt.Sprintf("%d.00", rubles) }

// TestGateway — страница «Оплатить / Отказаться» на самом бэкенде. Деньги не списываются.
type TestGateway struct{ PublicURL string }

func (TestGateway) Name() string { return "test" }

func (g TestGateway) Create(_ context.Context, req CreateRequest) (Created, error) {
	return Created{ProviderID: req.PaymentID, ConfirmationURL: strings.TrimRight(g.PublicURL, "/") + "/pay/test/" + req.PaymentID}, nil
}

func (TestGateway) Status(context.Context, string) (Result, error) {
	return Result{}, errors.New("тестовый шлюз хранит статус на сервере")
}

// YooKassa — API v3, одностадийные платежи с переадресацией на страницу оплаты.
type YooKassa struct {
	ShopID    string
	SecretKey string
	BaseURL   string // https://api.yookassa.ru/v3; в тестах — адрес заглушки
	// SendReceipt включает передачу данных для чека 54-ФЗ (нужно, если в магазине подключены «Чеки от ЮKassa»).
	SendReceipt bool
	VatCode     int
	Client      *http.Client
}

func (*YooKassa) Name() string { return "yookassa" }

type ykAmount struct {
	Value    string `json:"value"`
	Currency string `json:"currency"`
}

type ykPayment struct {
	ID       string   `json:"id"`
	Status   string   `json:"status"`
	Amount   ykAmount `json:"amount"`
	Metadata struct {
		PaymentID string `json:"payment_id"`
	} `json:"metadata"`
	Confirmation struct {
		ConfirmationURL string `json:"confirmation_url"`
	} `json:"confirmation"`
}

func rub(amount int) ykAmount { return ykAmount{Value: Amount(amount), Currency: "RUB"} }

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func (y *YooKassa) Create(ctx context.Context, req CreateRequest) (Created, error) {
	body := map[string]any{
		"amount":       rub(req.Amount),
		"capture":      true,
		"confirmation": map[string]string{"type": "redirect", "return_url": req.ReturnURL},
		"description":  clip(req.Description, 128),
		"metadata":     map[string]string{"payment_id": req.PaymentID},
	}
	if y.SendReceipt {
		body["receipt"] = map[string]any{
			"customer": map[string]string{"phone": strings.TrimPrefix(req.CustomerPhone, "+")},
			"items": []map[string]any{{
				"description": clip(req.Description, 128), "quantity": "1.00", "amount": rub(req.Amount),
				"vat_code": y.VatCode, "payment_mode": "full_payment", "payment_subject": "service",
			}},
		}
	}
	var out ykPayment
	if err := y.do(ctx, http.MethodPost, "/payments", req.PaymentID, body, &out); err != nil {
		return Created{}, err
	}
	if out.ID == "" || out.Confirmation.ConfirmationURL == "" {
		return Created{}, errors.New("yookassa: в ответе нет id или confirmation_url")
	}
	return Created{ProviderID: out.ID, ConfirmationURL: out.Confirmation.ConfirmationURL}, nil
}

func (y *YooKassa) Status(ctx context.Context, providerID string) (Result, error) {
	var out ykPayment
	if err := y.do(ctx, http.MethodGet, "/payments/"+providerID, "", nil, &out); err != nil {
		return Result{}, err
	}
	res := Result{Status: Pending, Amount: out.Amount.Value, Currency: out.Amount.Currency, PaymentID: out.Metadata.PaymentID}
	switch out.Status {
	case "succeeded":
		res.Status = Succeeded
	case "canceled":
		res.Status = Canceled
	}
	return res, nil
}

func (y *YooKassa) do(ctx context.Context, method, path, idempotenceKey string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	base := y.BaseURL
	if base == "" {
		base = "https://api.yookassa.ru/v3"
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, reader)
	if err != nil {
		return err
	}
	req.SetBasicAuth(y.ShopID, y.SecretKey)
	req.Header.Set("Content-Type", "application/json")
	if idempotenceKey != "" {
		req.Header.Set("Idempotence-Key", idempotenceKey)
	}
	client := y.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("yookassa: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("yookassa: %s %s: HTTP %d: %s", method, path, resp.StatusCode, clip(string(raw), 300))
	}
	return json.Unmarshal(raw, out)
}

// Notification — уведомление ЮKassa. Оно не подписано, поэтому статус всегда перепроверяется через API.
type Notification struct {
	Type   string `json:"type"`
	Event  string `json:"event"`
	Object struct {
		ID string `json:"id"`
	} `json:"object"`
}

// Disabled — оплата не настроена: нет ключей ЮKassa и тестовый шлюз выключен.
type Disabled struct{}

func (Disabled) Name() string { return "disabled" }

func (Disabled) Create(context.Context, CreateRequest) (Created, error) {
	return Created{}, errors.New("оплата не настроена")
}

func (Disabled) Status(context.Context, string) (Result, error) {
	return Result{}, errors.New("оплата не настроена")
}
