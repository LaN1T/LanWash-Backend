// Package config читает настройки из переменных окружения.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	ListenAddr string
	// MetricsAddr — адрес /metrics (Prometheus); пусто — метрики не отдаются. Публиковать наружу не нужно.
	MetricsAddr string
	DatabaseURL string
	PublicURL   string
	// WebAppURL — адрес веб-приложения: туда браузер возвращается после оплаты из веба. Пусто — как у Android.
	WebAppURL  string
	AppSecret  string
	MediaDir   string
	TrustProxy bool
	// LegacyClientQR — принимать постоянный QR клиента из приложений 1.4. По умолчанию включено на время перехода.
	LegacyClientQR bool
	// CORSOrigins — сайты, с которых браузер может звать API (анкета подключения мойки на лендинге).
	CORSOrigins []string

	YooKassaShopID      string
	YooKassaSecretKey   string
	YooKassaAPIURL      string
	YooKassaSendReceipt bool
	YooKassaVatCode     int
	TestGateway         bool
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func flag(key string) bool {
	v, _ := strconv.ParseBool(env(key, "false"))
	return v
}

func flagDefault(key string, fallback bool) bool {
	v, err := strconv.ParseBool(env(key, strconv.FormatBool(fallback)))
	if err != nil {
		return fallback
	}
	return v
}

func list(v string) []string {
	var out []string
	for _, item := range strings.Split(v, ",") {
		if item = strings.TrimRight(strings.TrimSpace(item), "/"); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func Load() (Config, error) {
	vat, err := strconv.Atoi(env("YOOKASSA_VAT_CODE", "1"))
	if err != nil || vat < 1 || vat > 12 {
		return Config{}, errors.New("YOOKASSA_VAT_CODE: код ставки НДС ЮKassa от 1 до 12")
	}
	c := Config{
		ListenAddr:          env("LISTEN_ADDR", ":8080"),
		MetricsAddr:         env("METRICS_ADDR", ""),
		DatabaseURL:         env("DATABASE_URL", ""),
		PublicURL:           strings.TrimRight(env("PUBLIC_URL", ""), "/"),
		WebAppURL:           strings.TrimRight(env("WEB_APP_URL", "https://app.lanwash.ru"), "/"),
		AppSecret:           env("APP_SECRET", ""),
		MediaDir:            env("MEDIA_DIR", "/data/media"),
		TrustProxy:          flag("TRUST_PROXY"),
		LegacyClientQR:      flagDefault("LEGACY_CLIENT_QR", true),
		CORSOrigins:         list(env("CORS_ORIGINS", "https://lanwash.ru,https://www.lanwash.ru,https://mixelka75.github.io,https://lan1t.github.io")),
		YooKassaShopID:      env("YOOKASSA_SHOP_ID", ""),
		YooKassaSecretKey:   env("YOOKASSA_SECRET_KEY", ""),
		YooKassaAPIURL:      env("YOOKASSA_API_URL", "https://api.yookassa.ru/v3"),
		YooKassaSendReceipt: flag("YOOKASSA_SEND_RECEIPT"),
		YooKassaVatCode:     vat,
		TestGateway:         flag("PAYMENTS_TEST_GATEWAY"),
	}
	if c.DatabaseURL == "" {
		return c, errors.New("DATABASE_URL не задан")
	}
	if len(c.AppSecret) < 32 {
		return c, errors.New("APP_SECRET должен быть не короче 32 символов (openssl rand -hex 32)")
	}
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return c, fmt.Errorf("PUBLIC_URL должен быть адресом сервера, например https://api.example.ru")
	}
	if c.WebAppURL != "" {
		if w, err := url.Parse(c.WebAppURL); err != nil || w.Host == "" || (w.Scheme != "https" && w.Scheme != "http") {
			return c, fmt.Errorf("WEB_APP_URL должен быть адресом веб-приложения, например https://app.lanwash.ru")
		}
	}
	if (c.YooKassaShopID == "") != (c.YooKassaSecretKey == "") {
		return c, errors.New("для ЮKassa нужны оба значения: YOOKASSA_SHOP_ID и YOOKASSA_SECRET_KEY")
	}
	return c, nil
}

// YooKassaEnabled — заданы ли ключи магазина.
func (c Config) YooKassaEnabled() bool { return c.YooKassaShopID != "" }
