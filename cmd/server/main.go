// Command server runs the payments API and the outbox delivery worker.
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

	"github.com/rohitgmehta029-cyber/go-payments-service/internal/httpapi"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/idempotency"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/outbox"
	"github.com/rohitgmehta029-cyber/go-payments-service/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	addr := env("ADDR", ":8080")
	if port := os.Getenv("PORT"); port != "" { // set by hosts such as Render
		addr = ":" + port
	}
	providerSecret := env("PROVIDER_WEBHOOK_SECRET", "")
	if providerSecret == "" {
		providerSecret = "whsec_dev_provider"
		logger.Warn("PROVIDER_WEBHOOK_SECRET not set, using the development secret")
	}

	st := store.NewMemory()
	api := httpapi.New(httpapi.Config{
		Store:          st,
		Idempotency:    idempotency.NewCache(24*time.Hour, time.Now),
		ProviderSecret: []byte(providerSecret),
		Now:            time.Now,
		Logger:         logger,
	})

	var sender outbox.Sender = outbox.LogSender{Logger: logger}
	if url := env("MERCHANT_WEBHOOK_URL", ""); url != "" {
		sender = &outbox.HTTPSender{
			URL:    url,
			Secret: []byte(env("MERCHANT_WEBHOOK_SECRET", "whsec_dev_merchant")),
			Client: &http.Client{Timeout: 5 * time.Second},
			Now:    time.Now,
		}
	}
	worker := &outbox.Worker{
		Queue:        st,
		Sender:       sender,
		Backoff:      outbox.Backoff{Base: time.Second, Max: 5 * time.Minute},
		MaxAttempts:  8,
		BatchSize:    50,
		Lease:        30 * time.Second,
		PollInterval: 500 * time.Millisecond,
		Now:          time.Now,
		Logger:       logger,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go worker.Run(ctx)

	srv := &http.Server{
		Addr:              addr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", addr)
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		logger.Info("shutting down")
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
