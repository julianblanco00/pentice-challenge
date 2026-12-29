// Command guest-device simulates the guest's phone receiving booking confirmations.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"pentice-booking/internal/device"
	"pentice-booking/internal/storage"
)

func main() {
	guest := flag.String("guest", "", "guest contact this device belongs to (required)")
	addr := flag.String("addr", ":4000", "listen address")
	endpoint := flag.String("endpoint", "", "URL the server should push to (default http://localhost<addr>/notifications)")
	serverURL := flag.String("server", "http://localhost:3000", "booking server URL, for acks")
	dataDir := flag.String("data", "data-device", "where the inbox is stored")
	offlineFor := flag.Duration("offline-for", 0, "start offline for this long")
	ackDropRate := flag.Float64("ack-drop", 0, "probability [0-1] that an ack is lost")
	flag.Parse()
	if *guest == "" {
		flag.Usage()
		os.Exit(2)
	}
	if *endpoint == "" {
		*endpoint = "http://localhost" + *addr + "/notifications"
	}

	log := slog.New(slog.NewTextHandler(os.Stdout, nil)).With("guest", *guest)
	cfg := config{guest: *guest, addr: *addr, endpoint: *endpoint, serverURL: *serverURL, dataDir: *dataDir, offlineFor: *offlineFor, ackDropRate: *ackDropRate}
	if err := run(log, cfg); err != nil {
		log.Error("device stopped", "err", err)
		os.Exit(1)
	}
}

type config struct {
	guest, addr, endpoint, serverURL, dataDir string
	offlineFor                                time.Duration
	ackDropRate                               float64
}

func run(log *slog.Logger, cfg config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	inbox, err := device.OpenInbox(ctx, storage.NewFilePersister(cfg.dataDir))
	if err != nil {
		return err
	}
	ack := device.HTTPAcker(cfg.serverURL)
	lossy := func(ctx context.Context, code string) error {
		if rand.Float64() < cfg.ackDropRate {
			return errors.New("ack lost (simulated)")
		}
		return ack(ctx, code)
	}
	dev := device.New(inbox, lossy, log)
	defer dev.Close()

	if cfg.offlineFor > 0 {
		dev.SetOnline(false)
		// Coming back online re-registers, like the app's connectivity callback.
		timer := time.AfterFunc(cfg.offlineFor, func() {
			dev.SetOnline(true)
			registerUntilDone(ctx, log, cfg.serverURL, cfg.guest, cfg.endpoint)
		})
		defer timer.Stop()
	}

	go registerUntilDone(ctx, log, cfg.serverURL, cfg.guest, cfg.endpoint)

	srv := &http.Server{Addr: cfg.addr, Handler: dev.Handler(), ReadHeaderTimeout: 5 * time.Second}
	errCh := make(chan error, 1)
	go func() {
		log.Info("guest device listening", "addr", cfg.addr, "server", cfg.serverURL, "offlineFor", cfg.offlineFor, "ackDropRate", cfg.ackDropRate)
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

// registerUntilDone retries until the server accepts the registration, like an app
// that keeps trying to register its push token until it has connectivity.
func registerUntilDone(ctx context.Context, log *slog.Logger, serverURL, guest, endpoint string) {
	for wait := time.Second; ; wait = min(2*wait, 30*time.Second) {
		err := device.Register(ctx, serverURL, guest, endpoint)
		if err == nil {
			log.Info("registered with server", "endpoint", endpoint)
			return
		}
		log.Warn("registration failed, retrying", "err", err, "in", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
