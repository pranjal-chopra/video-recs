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

	_ "time/tzdata" // embed timezone data so America/Los_Angeles works in minimal images

	"github.com/redis/go-redis/v9"

	"video-recs/internal/api"
	"video-recs/internal/config"
	"video-recs/internal/recommend"
	"video-recs/internal/store"
	"video-recs/internal/youtube"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	startCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pg, err := store.NewPostgres(startCtx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pg.Close()

	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPassword})
	defer rdb.Close()
	if err := rdb.Ping(startCtx).Err(); err != nil {
		return err
	}

	var yt youtube.Provider = youtube.NewClient(cfg.YouTubeAPIKey, cfg.Region, cfg.Language)
	if cfg.YouTubeMock {
		log.Warn("YOUTUBE_MOCK is on: serving fake videos, no YouTube calls")
		yt = youtube.Mock{}
	}

	rec, err := recommend.NewService(pg, rdb, yt, cfg.YouTubeDailyQuota, log)
	if err != nil {
		return err
	}
	srv, err := api.NewServer(cfg, log, pg, rdb, rec)
	if err != nil {
		return err
	}

	httpSrv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           srv.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr)
		errCh <- httpSrv.ListenAndServe()
	}()

	stop, stopFn := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopFn()

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-stop.Done():
		log.Info("shutting down")
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutCancel()
		return httpSrv.Shutdown(shutCtx)
	}
	return nil
}
