package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	_ "time/tzdata"

	"github.com/robfig/cron/v3"
	"github.com/withzu/kura/internal/kura"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Println("kura", kura.Version)
		return
	}
	os.Exit(run())
}

func run() int {
	cfg, err := kura.LoadConfig()
	log := newLogger(cfg)
	if err != nil {
		for _, e := range strings.Split(err.Error(), "\n") {
			log.Error("invalid configuration", "err", e)
		}
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	k, err := kura.New(ctx, cfg, log)
	if err != nil {
		log.Error("startup failed", "err", err)
		return 1
	}
	defer k.Close()

	once := cfg.Schedule == "" || strings.EqualFold(cfg.Schedule, "once")
	schedule := cfg.Schedule
	if once {
		schedule = "once"
	}
	log.Info("kura started", "version", kura.Version, "schedule", schedule, "auth", authMode(cfg),
		"bucket", cfg.S3.Bucket, "concurrency", cfg.Concurrency, "retention", cfg.Retention)

	if once {
		if err := k.Run(ctx); err != nil {
			return 1
		}
		return 0
	}

	c := cron.New(cron.WithLogger(cron.DiscardLogger))
	if _, err := c.AddFunc(cfg.Schedule, func() { _ = k.Run(ctx) }); err != nil {
		log.Error("invalid configuration", "err", fmt.Errorf("KURA_SCHEDULE: %w", err))
		return 2
	}
	c.Start()
	if cfg.RunOnStart {
		go func() { _ = k.Run(ctx) }()
	}
	if entries := c.Entries(); len(entries) > 0 {
		log.Info("next scheduled run", "at", entries[0].Next.Format("2006-01-02 15:04:05 MST"))
	}

	<-ctx.Done()
	log.Info("shutting down")
	<-c.Stop().Done()
	k.Wait()
	return 0
}

func authMode(cfg *kura.Config) string {
	var modes []string
	switch {
	case cfg.GitHubAppID != "":
		modes = append(modes, "github-app")
	case cfg.GitHubToken != "":
		modes = append(modes, "github-token")
	}
	if cfg.SSHKey != "" {
		modes = append(modes, "ssh-key")
	}
	if len(modes) == 0 {
		return "anonymous"
	}
	return strings.Join(modes, "+")
}

func newLogger(cfg *kura.Config) *slog.Logger {
	level := slog.LevelInfo
	_ = level.UnmarshalText([]byte(cfg.LogLevel))
	opts := &slog.HandlerOptions{Level: level}
	if strings.EqualFold(cfg.LogFormat, "json") {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}
