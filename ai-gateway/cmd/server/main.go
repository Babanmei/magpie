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

	"github.com/Babanmei/magpie/ai-gateway/internal/config"
	"github.com/Babanmei/magpie/ai-gateway/internal/db"
	"github.com/Babanmei/magpie/ai-gateway/internal/handler"
	"github.com/Babanmei/magpie/ai-gateway/internal/keypool"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("启动失败", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := db.Open(ctx, cfg.DatabaseURL, cfg.MasterKey)
	if err != nil {
		return err
	}
	defer store.Close()
	pool := keypool.New(store, cfg.MasterKey, cfg.KeyCooldown)
	if err := pool.Refresh(ctx, true); err != nil {
		return err
	}
	go pool.Run(ctx)

	h := handler.New(cfg, store, pool)
	srv := &http.Server{Addr: ":" + cfg.Port, Handler: h.Router(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	slog.Info("网关已启动", "port", cfg.Port)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	slog.Info("正在退出，等待进行中的生成完成")
	grace, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	go func() {
		if err := srv.Shutdown(grace); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			slog.Warn("关闭 HTTP 服务", "err", err)
		}
	}()
	h.Drain(grace)
	return nil
}
