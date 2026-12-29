package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"pentice-booking/internal/app"
	"pentice-booking/internal/service"
	"pentice-booking/internal/storage"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	addr := cmp.Or(os.Getenv("ADDR"), ":3000")
	dataDir := cmp.Or(os.Getenv("DATA_DIR"), "data")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a, err := app.New(ctx, storage.NewFilePersister(dataDir), service.DeliveryConfig{
		PollInterval:   time.Second,
		SendTimeout:    3 * time.Second,
		BaseBackoff:    time.Second,
		MaxBackoff:     30 * time.Second,
		FastWindow:     5 * time.Minute,
		SlowMaxBackoff: 15 * time.Minute,
		Concurrency:    8,
	}, log)
	if err != nil {
		return err
	}

	workerCtx, stopWorker := context.WithCancel(context.Background())
	var worker sync.WaitGroup
	worker.Go(func() { a.Deliveries.Run(workerCtx) })
	defer func() {
		stopWorker()
		worker.Wait()
	}()

	srv := &http.Server{Addr: addr, Handler: a.Handler, ReadHeaderTimeout: 5 * time.Second}
	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", addr, "dataDir", dataDir)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
	return nil
}
