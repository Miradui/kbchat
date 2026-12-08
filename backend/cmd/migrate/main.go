package main

import (
	"context"
	"flag"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"

	"kbchat/backend/internal/config"
	"kbchat/backend/internal/logger"
	"kbchat/backend/internal/migration"
)

func main() { os.Exit(run()) }
func run() int {
	target := flag.String("migration", "", "migrate through the named file, including pending predecessors")
	timeout := flag.Duration("timeout", 30*time.Minute, "overall deadline, including waiting for another migration process")
	status := flag.Bool("status", false, "show applied, pending and adoptable migrations without changing the database")
	flag.Parse()
	cfg := config.Load()
	log := logger.New(cfg)
	defer func() { _ = log.Sync() }()
	if flag.NArg() != 0 {
		log.Error("unexpected positional arguments; use -migration only to limit the target")
		return 1
	}
	if *timeout <= 0 {
		log.Error("timeout must be positive")
		return 1
	}
	files, err := migration.LoadMigrations("migrations")
	if err != nil {
		log.Error("load migrations failed", zap.Error(err))
		return 1
	}
	if err = migration.ValidateTarget(files, *target); err != nil {
		log.Error("select migrations failed", zap.Error(err))
		return 1
	}
	if cfg.DatabaseURL == "" {
		log.Error("DATABASE_URL is required")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("connect database failed", zap.String("reason", migration.SafeError(err)))
		return 1
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	result, err := migration.Run(ctx, conn, files, migration.Options{Target: *target, StatusOnly: *status, OnEvent: func(event migration.Event) {
		log.Info("migration", zap.String("file", event.Name), zap.String("state", event.State))
	}})
	if err != nil {
		log.Error("migration failed", zap.Error(err))
		return 1
	}
	log.Info("migration complete", zap.Int("applied", result.Applied), zap.Int("adopted", result.Adopted), zap.Bool("statusOnly", *status))
	return 0
}
