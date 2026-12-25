package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mirza-src/agy-openai/internal/agy"
	"github.com/mirza-src/agy-openai/internal/config"
	"github.com/mirza-src/agy-openai/internal/openai"
	"github.com/mirza-src/agy-openai/internal/session"
)

var version = "dev"

func main() {
	cfg, err := config.ParseFlags(os.Args[1:])
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	store := session.NewStore(cfg.StateDir)
	runner := &agy.CLIRunner{Bin: cfg.AgyBin}
	defer runner.Close()
	handler := openai.NewHandler(cfg, store, runner)

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Printf("agy-openai %s listening on http://%s (agy=%s)", version, cfg.Listen, cfg.AgyBin)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}
