package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/theesfeld/tersewire/internal/app"
	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/gateway"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("tersewire: %v", err)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	initCtx, initCancel := context.WithTimeout(context.Background(), 30*time.Second)
	application, err := app.New(initCtx, cfg)
	initCancel()
	if err != nil {
		return err
	}

	handler := gateway.New(gateway.Services{
		Config:        application.Config,
		DB:            application.DB,
		Redis:         application.Redis,
		Gizmoduck:     application.Gizmoduck,
		Flock:         application.Flock,
		Media:         application.Media,
		Notifications: application.Notifications,
		Tweetypie:     application.Tweetypie,
		Engagement:    application.Engagement,
		Timeline:      application.Timeline,
		Earlybird:     application.Earlybird,
	})

	srv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		WriteTimeout:      0, // Disabled so long-lived SSE streams (/api/v1/stream) never time out.
	}

	ln, err := net.Listen("tcp", cfg.Addr())
	if err != nil {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = application.Close(closeCtx)
		closeCancel()
		return err
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf(
			"Tersewire listening on %s | max_post_chars=%d | feed_order=reverse_chronological",
			cfg.Addr(),
			cfg.PostMaxChars,
		)
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var runErr error
	select {
	case <-sigCtx.Done():
		log.Printf("Tersewire shutting down gracefully...")
	case serveErr := <-errCh:
		if serveErr != nil {
			runErr = serveErr
		}
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("HTTP server shutdown forced close: %v", err)
		_ = srv.Close()
	}
	shutdownCancel()

	closeCtx, closeCancel := context.WithTimeout(context.Background(), 15*time.Second)
	if err := application.Close(closeCtx); err != nil && runErr == nil {
		runErr = err
	}
	closeCancel()

	return runErr
}
