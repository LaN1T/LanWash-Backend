// Команда api — HTTP-сервер LanWash.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mixelka75/lanwash-backend/internal/app"
	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/config"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/httpapi"
	"github.com/mixelka75/lanwash-backend/internal/media"
	"github.com/mixelka75/lanwash-backend/internal/payments"
)

func main() {
	// healthcheck для Docker: в distroless-образе нет curl, поэтому проверку делает сам бинарник.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func provider(cfg config.Config) payments.Provider {
	switch {
	case cfg.YooKassaEnabled():
		return &payments.YooKassa{ShopID: cfg.YooKassaShopID, SecretKey: cfg.YooKassaSecretKey, BaseURL: cfg.YooKassaAPIURL,
			SendReceipt: cfg.YooKassaSendReceipt, VatCode: cfg.YooKassaVatCode}
	case cfg.TestGateway:
		return payments.TestGateway{PublicURL: cfg.PublicURL}
	default:
		return payments.Disabled{}
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Миграции — отдельным пулом без таймаутов: создание индекса на большой таблице может идти дольше лимита запросов API.
	migrations, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	err = db.Migrate(ctx, migrations)
	migrations.Close()
	if err != nil {
		return err
	}
	pool, err := db.OpenWith(ctx, cfg.DatabaseURL, db.ServerLimits)
	if err != nil {
		return err
	}
	defer pool.Close()
	box, err := auth.NewBox(cfg.AppSecret)
	if err != nil {
		return err
	}
	pay := provider(cfg)
	svc := app.New(pool, box, &media.Store{Dir: cfg.MediaDir}, pay, app.Config{PublicURL: cfg.PublicURL, WebAppURL: cfg.WebAppURL, LegacyClientQR: cfg.LegacyClientQR}, log)
	log.Info("starting", "addr", cfg.ListenAddr, "payments", pay.Name())

	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			if err := svc.Maintain(ctx); err != nil && ctx.Err() == nil {
				log.Error("maintenance", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	metrics := httpapi.NewMetrics()
	if cfg.MetricsAddr != "" {
		var gauges []httpapi.Gauge
		for _, name := range []string{"db_conns_total", "db_conns_acquired", "db_conns_max", "db_acquire_wait_total",
			"media_free_bytes", "media_free_share", "maintenance_last_success_seconds"} {
			gauges = append(gauges, httpapi.Gauge{Name: "lanwash_" + name, Help: name, Value: func() float64 { return svc.Stats()[name] }})
		}
		metricsServer := &http.Server{Addr: cfg.MetricsAddr, Handler: metrics.Handler(gauges), ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := metricsServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("metrics", "err", err)
			}
		}()
		defer metricsServer.Close()
	}

	server := &http.Server{
		Addr: cfg.ListenAddr,
		Handler: httpapi.New(svc, httpapi.Config{TrustProxy: cfg.TrustProxy, CORSOrigins: cfg.CORSOrigins,
			Metrics: metrics}, log),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	errs := make(chan error, 1)
	go func() { errs <- server.ListenAndServe() }()
	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	}
	return nil
}

func healthcheck() int {
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	if addr[0] == ':' {
		addr = "127.0.0.1" + addr
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + addr + "/healthz")
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
