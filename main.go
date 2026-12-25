package main

import (
	"context"
	"embed"
	"io/fs"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/LemonZuo/homer/internal/buildinfo"
	"github.com/LemonZuo/homer/internal/config"
	"github.com/LemonZuo/homer/internal/logx"
	"github.com/LemonZuo/homer/internal/router"
)

// shutdownTimeout 收到退出信号后的总收尾时限，须小于 docker-compose.yml 的 stop_grace_period。
const shutdownTimeout = 25 * time.Second

//go:embed all:frontend/dist
var frontendFS embed.FS

func main() {
	cfg := config.Load()
	logx.Init(cfg.LogLevel)

	logx.Info("homer starting",
		"version", buildinfo.Version,
		"commit", buildinfo.Commit,
		"build", buildinfo.BuildID,
		"log_level", cfg.LogLevel,
	)

	dist, err := fs.Sub(frontendFS, "frontend/dist")
	if err != nil {
		logx.Fatal("sub frontend/dist", "err", err)
	}

	engine, shutdown, err := buildServer(cfg, dist)
	if err != nil {
		logx.Fatal("build server", "err", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{
		Addr:    cfg.ListenAddr(),
		Handler: router.CancelStreamsOn(ctx, engine.Handler()),
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	logx.Info("server listening", "url", cfg.ListenURL())

	select {
	case err := <-serveErr:
		logx.Fatal("run server", "err", err)
	case <-ctx.Done():
	}
	stop() // 恢复默认信号处理：收尾期间再收到一次信号就直接退出

	logx.Info("homer shutting down", "timeout", shutdownTimeout.String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	// 先停 HTTP，避免收尾期间又有请求触发新任务。
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logx.Warn("http shutdown incomplete", "err", err)
	}
	shutdown(shutdownCtx)
	logx.Info("homer stopped")
}
