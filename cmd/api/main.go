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

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	box, err := auth.NewBox(cfg.AppSecret)
	if err != nil {
		return err
	}
	pay := provider(cfg)
	svc := app.New(pool, box, &media.Store{Dir: cfg.MediaDir}, pay, app.Config{PublicURL: cfg.PublicURL}, log)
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

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           httpapi.New(svc, httpapi.Config{TrustProxy: cfg.TrustProxy, CORSOrigins: cfg.CORSOrigins}, log),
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
