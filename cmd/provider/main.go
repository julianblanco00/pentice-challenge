// Command provider simulates the SMS gateway and email service (like Twilio and SendGrid).
package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"pentice-booking/internal/provider"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("provider stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	addr := cmp.Or(os.Getenv("ADDR"), ":3001")
	secret := os.Getenv("PROVIDER_SECRET")
	if secret == "" {
		return errors.New("PROVIDER_SECRET is required: receipts are signed with it")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	p := provider.New([]byte(secret), log)
	defer p.Close()
	srv := &http.Server{Addr: addr, Handler: p.Handler(), ReadHeaderTimeout: 5 * time.Second}
	errCh := make(chan error, 1)
	go func() {
		log.Info("SMS/email provider listening", "addr", addr)
		errCh <- srv.ListenAndServe()
	}()
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
	return nil
}
