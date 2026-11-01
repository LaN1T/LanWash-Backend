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
	ListenAddr  string
	DatabaseURL string
	PublicURL   string
	AppSecret   string
	MediaDir    string
	TrustProxy  bool
	// CORSOrigins — сайты, с которых браузер может звать API (анкета подключения мойки на лендинге).
	CORSOrigins []string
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
	c := Config{
		ListenAddr:  env("LISTEN_ADDR", ":8080"),
		DatabaseURL: env("DATABASE_URL", ""),
		PublicURL:   strings.TrimRight(env("PUBLIC_URL", ""), "/"),
		AppSecret:   env("APP_SECRET", ""),
		MediaDir:    env("MEDIA_DIR", "/data/media"),
		TrustProxy:  flag("TRUST_PROXY"),
		CORSOrigins: list(env("CORS_ORIGINS", "https://lanwash.ru,https://www.lanwash.ru,https://app.lanwash.ru,https://mixelka75.github.io,https://lan1t.github.io")),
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
	return c, nil
}
