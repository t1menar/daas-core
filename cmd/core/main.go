package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/t1menar/daas-core/internal/catalog"
	"github.com/t1menar/daas-core/internal/docs"
	"github.com/t1menar/daas-core/internal/graph"
	"github.com/t1menar/daas-core/internal/identity"
	"github.com/t1menar/daas-core/internal/ops"
	"github.com/t1menar/daas-core/internal/platform/config"
	"github.com/t1menar/daas-core/internal/platform/crypto"
	"github.com/t1menar/daas-core/internal/platform/httpx"
	"github.com/t1menar/daas-core/internal/platform/log"
	"github.com/t1menar/daas-core/internal/platform/outbox"
	"github.com/t1menar/daas-core/internal/platform/postgres"
	"github.com/t1menar/daas-core/internal/platform/qdrant"
	"github.com/t1menar/daas-core/internal/platform/rabbit"
	"github.com/t1menar/daas-core/internal/resolver"
)

func main() {
	os.Exit(run(os.Environ(), os.Stdout))
}

func run(environ []string, stdout io.Writer) int {
	cfg, handler, code := prepare(environ, stdout)
	if code != 0 {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	version, err := postgres.Migrate(ctx, cfg.MigratorDatabaseURL())
	if err != nil {
		slog.Error("migrate", "err", err.Error())
		return 1
	}
	slog.Info("migrate", "version", version)
	if err := serve(ctx, cfg, handler); err != nil {
		slog.Error("http", "err", err.Error())
		return 1
	}
	return 0
}

func serve(ctx context.Context, cfg config.Config, handler http.Handler) error {
	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	broker := rabbit.NewClient(cfg.RabbitMQURL(), time.Duration(cfg.RabbitHeartbeatSec)*time.Second)
	defer func() { _ = broker.Close() }()
	go runOutbox(workerCtx, cfg, broker)
	go runDLQ(workerCtx, cfg, broker)
	go runResolver(workerCtx, cfg, broker)
	server := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- server.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
		err := <-errCh
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func runOutbox(ctx context.Context, cfg config.Config, broker *rabbit.Client) {
	dispatcher := outbox.New(cfg.DatabaseURL(), brokerPublisher{client: broker}, slog.Default())
	err := dispatcher.Run(ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("outbox", "err", err.Error())
	}
}

func runResolver(ctx context.Context, cfg config.Config, broker *rabbit.Client) {
	worker := resolver.NewWorker(resolver.NewService(resolver.NewRepo(cfg.DatabaseURL())), resolver.NewRabbitConsumer(broker), slog.Default())
	err := worker.Run(ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("resolver", "err", err.Error())
	}
}

func runDLQ(ctx context.Context, cfg config.Config, broker *rabbit.Client) {
	worker := ops.NewWorker(ops.NewService(ops.NewRepo(cfg.DatabaseURL())), ops.NewRabbitConsumer(broker), slog.Default())
	err := worker.Run(ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("dlq", "err", err.Error())
	}
}

type brokerPublisher struct {
	client *rabbit.Client
}

func (p brokerPublisher) Publish(ctx context.Context, msg outbox.Message) error {
	return p.client.Publish(ctx, rabbit.Message{
		Exchange:   msg.Exchange,
		RoutingKey: msg.RoutingKey,
		Body:       msg.Body,
		Expiration: msg.Expiration,
	})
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
	sections := docs.NewService(docs.NewRepo(cfg.DatabaseURL()))
	graphs := graph.NewService(graph.NewRepo(cfg.DatabaseURL()), cfg.ImpactDepth)
	resolved := resolver.NewService(resolver.NewRepo(cfg.DatabaseURL()))
	jobs := ops.NewJobs(ops.NewRepo(cfg.DatabaseURL()))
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
			docs.Mount(mux, sections)
			graph.Mount(mux, graphs)
			resolver.Mount(mux, resolved)
			ops.Mount(mux, jobs)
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
