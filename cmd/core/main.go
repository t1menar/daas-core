package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/t1menar/daas-core/internal/catalog"
	"github.com/t1menar/daas-core/internal/identity"
	"github.com/t1menar/daas-core/internal/platform/config"
	"github.com/t1menar/daas-core/internal/platform/crypto"
	"github.com/t1menar/daas-core/internal/platform/httpx"
	"github.com/t1menar/daas-core/internal/platform/log"
	"github.com/t1menar/daas-core/internal/platform/postgres"
	"github.com/t1menar/daas-core/internal/platform/qdrant"
	"github.com/t1menar/daas-core/internal/platform/rabbit"
)

func main() {
	os.Exit(run(os.Environ(), os.Stdout))
}

func run(environ []string, stdout io.Writer) int {
	cfg, handler, code := prepare(environ, stdout)
	if code != 0 {
		return code
	}
	version, err := postgres.Migrate(context.Background(), cfg.MigratorDatabaseURL())
	if err != nil {
		slog.Error("migrate", "err", err.Error())
		return 1
	}
	slog.Info("migrate", "version", version)
	server := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("http", "err", err.Error())
		return 1
	}
	return 0
}

func prepare(environ []string, stdout io.Writer) (config.Config, http.Handler, int) {
	logger := log.New(stdout, "info")
	slog.SetDefault(logger)
	cfg, err := config.Load(environ)
	if err != nil {
		logInvalid(logger, err)
		return config.Config{}, nil, 1
	}
	logger = log.New(stdout, cfg.LogLevel)
	slog.SetDefault(logger)
	logger.Info("config", "config", cfg)
	handler, err := newHandler(cfg)
	if err != nil {
		logger.Error("CONFIG_INVALID", "env", "DAAS_TOKEN_ENCRYPTION_KEY", "reason", config.ReasonKey)
		return config.Config{}, nil, 1
	}
	return cfg, handler, 0
}

func newHandler(cfg config.Config) (http.Handler, error) {
	box, err := crypto.New(cfg.TokenKey(), cfg.TokenKeyPrevious())
	if err != nil {
		return nil, err
	}
	svc := identity.NewService(identity.NewRepo(cfg.DatabaseURL()), box)
	services := catalog.NewService(catalog.NewRepo(cfg.DatabaseURL()))
	return httpx.New(httpx.Deps{
		Postgres: func(ctx context.Context) error {
			return postgres.Ping(ctx, cfg.DatabaseURL())
		},
		Rabbit: func(ctx context.Context) error {
			return rabbit.Ping(ctx, cfg.RabbitMQURL(), time.Duration(cfg.RabbitHeartbeatSec)*time.Second)
		},
		Qdrant: func(ctx context.Context) error {
			return qdrant.CheckCollections(ctx, cfg.QdrantURL, cfg.QdrantAPIKey())
		},
		Mount: func(mux *http.ServeMux) {
			identity.Mount(mux, svc)
			catalog.Mount(mux, services)
		},
	}), nil
}

func logInvalid(logger *slog.Logger, err error) {
	envName := ""
	reason := ""
	var inv *config.InvalidError
	if errors.As(err, &inv) {
		names := make([]string, 0, len(inv.Problems))
		reasons := make([]string, 0, len(inv.Problems))
		for _, problem := range inv.Problems {
			names = append(names, problem.Env)
			reasons = append(reasons, problem.Reason)
		}
		envName = strings.Join(names, ",")
		reason = strings.Join(reasons, ",")
	}
	logger.Error("CONFIG_INVALID", "env", envName, "reason", reason)
}
