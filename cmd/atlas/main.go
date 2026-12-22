package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/otisjosh/Joseph-Otitigbe/internal/adminui"
	"github.com/otisjosh/Joseph-Otitigbe/internal/audit"
	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
	"github.com/otisjosh/Joseph-Otitigbe/internal/observability"
	"github.com/otisjosh/Joseph-Otitigbe/internal/postgres"
	"github.com/otisjosh/Joseph-Otitigbe/internal/ratelimit"
	"github.com/otisjosh/Joseph-Otitigbe/internal/records"
	"github.com/otisjosh/Joseph-Otitigbe/internal/security"
	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

func newJSONLogger(output io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(output, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

type safeHTTPErrorWriter struct {
	logger *slog.Logger
}

func (w safeHTTPErrorWriter) Write(message []byte) (int, error) {
	w.logger.Error("http_server_internal_error")
	return len(message), nil
}

func newServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func loadDatabaseURL(getenv func(string) string) (string, error) {
	databaseURL := strings.TrimSpace(getenv("DATABASE_URL"))
	if databaseURL == "" {
		return "", errors.New("DATABASE_URL is required")
	}
	if _, err := pgxpool.ParseConfig(databaseURL); err != nil {
		return "", errors.New("DATABASE_URL is invalid")
	}
	return databaseURL, nil
}

func loadListenAddress(getenv func(string) string) (string, error) {
	addr := getenv("ATLAS_ADDR")
	if addr == "" {
		return ":8080", nil
	}
	if strings.TrimSpace(addr) != addr {
		return "", errors.New("ATLAS_ADDR must be a valid host:port address")
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return "", errors.New("ATLAS_ADDR must be a valid host:port address")
	}
	return addr, nil
}

func loadMigrationTimeout(getenv func(string) string) (time.Duration, error) {
	raw := strings.TrimSpace(getenv("ATLAS_MIGRATION_TIMEOUT"))
	if raw == "" {
		return 10 * time.Minute, nil
	}
	timeout, err := time.ParseDuration(raw)
	if err != nil || timeout < time.Second || timeout > time.Hour {
		return 0, errors.New("ATLAS_MIGRATION_TIMEOUT must be a duration between 1s and 1h")
	}
	return timeout, nil
}

func openDatabase(ctx context.Context) (*postgres.KeyStore, *postgres.Store, *pgxpool.Pool, error) {
	databaseURL, err := loadDatabaseURL(os.Getenv)
	if err != nil {
		return nil, nil, nil, err
	}
	return openDatabaseURL(ctx, databaseURL)
}

func openDatabaseURL(ctx context.Context, databaseURL string) (*postgres.KeyStore, *postgres.Store, *pgxpool.Pool, error) {
	pool, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := postgres.VerifySchema(ctx, pool); err != nil {
		pool.Close()
		return nil, nil, nil, fmt.Errorf("verify database schema: %w", err)
	}
	return postgres.NewKeyStore(pool), postgres.NewStore(pool), pool, nil
}

func migrateDatabase(args []string) error {
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("migrate does not accept positional arguments")
	}

	databaseURL, err := loadDatabaseURL(os.Getenv)
	if err != nil {
		return err
	}
	timeout, err := loadMigrationTimeout(os.Getenv)
	if err != nil {
		return err
	}
	options, err := postgres.LoadMigrationOptions(os.Getenv)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	pool, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	result, err := postgres.Migrate(ctx, pool, options)
	if err != nil {
		return err
	}
	if err := postgres.VerifySchema(ctx, pool); err != nil {
		return fmt.Errorf("verify migrated schema: %w", err)
	}
	newJSONLogger(os.Stderr).Info("migration_completed",
		slog.Int64("from_version", result.FromVersion),
		slog.Int64("to_version", result.ToVersion),
		slog.Any("applied_versions", result.AppliedVersions),
		slog.Int64("duration_ms", result.Duration.Milliseconds()),
	)
	return nil
}

func routes(keyStore *postgres.KeyStore, recordStore *postgres.Store, webhookStore *postgres.WebhookStore, pinger observability.Pinger, logger *slog.Logger, limiter *ratelimit.Limiter, auditor auth.AuthenticationAuditor) http.Handler {
	mux := http.NewServeMux()
	recordHandler := records.NewHandler(recordStore)
	keyHandler := auth.NewKeyHandler(auth.NewKeyManager(keyStore))
	auditHandler := audit.NewHandler(keyStore.AuditStore())
	webhookHandler := webhooks.NewHandler(webhookStore, nil)
	mux.Handle("/healthz", recordHandler)
	mux.Handle("/readyz", observability.NewReadinessHandler(pinger, 2*time.Second))
	mux.Handle("/records", recordHandler)
	mux.Handle("/records/", recordHandler)
	mux.Handle("/api-keys", keyHandler)
	mux.Handle("/api-keys/", keyHandler)
	mux.Handle("/roles", keyHandler)
	mux.Handle("/audit-logs", auditHandler)
	mux.Handle("/webhooks", webhookHandler)
	mux.Handle("/webhooks/", webhookHandler)
	mux.Handle("/admin/", adminui.NewHandler(os.Getenv("ATLAS_ADMIN_DIR")))
	var handler http.Handler
	switch {
	case limiter != nil && auditor != nil:
		handler = auth.MiddlewareWithLimiterAndAuditor(keyStore, mux, limiter, auditor)
	case limiter != nil:
		handler = auth.MiddlewareWithLimiter(keyStore, mux, limiter)
	case auditor != nil:
		handler = auth.MiddlewareWithAuditor(keyStore, mux, auditor)
	default:
		handler = auth.Middleware(keyStore, mux)
	}
	if limiter != nil {
		handler = limiter.Middleware(handler)
	}
	return observability.RequestLogging(logger, handler)
}

func runServer() error {
	databaseURL, err := loadDatabaseURL(os.Getenv)
	if err != nil {
		return err
	}
	addr, err := loadListenAddress(os.Getenv)
	if err != nil {
		return err
	}
	httpsConfig, err := security.LoadHTTPSConfig(os.Getenv)
	if err != nil {
		return err
	}
	limitConfig, err := ratelimit.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	limiter, err := ratelimit.New(limitConfig)
	if err != nil {
		return err
	}

	startupCtx, cancelStartup := context.WithTimeout(context.Background(), 20*time.Second)
	keyStore, recordStore, closer, err := openDatabaseURL(startupCtx, databaseURL)
	cancelStartup()
	if err != nil {
		return err
	}

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		closer.Close()
		return fmt.Errorf("listen on configured ATLAS_ADDR: %w", err)
	}

	logger := newJSONLogger(os.Stderr)
	auditor := auth.NewBoundedAuthenticationAuditor(keyStore.AuditStore(), auth.DefaultAuthenticationAuditInterval, auth.DefaultAuthenticationAuditMaxIdentities)
	webhookStore := postgres.NewWebhookStore(closer)
	handler := security.Headers(httpsConfig, security.RequireHTTPS(httpsConfig, routes(keyStore, recordStore, webhookStore, closer, logger, limiter, auditor)))
	server := newServer(addr, handler)
	server.ErrorLog = log.New(safeHTTPErrorWriter{logger: logger}, "", 0)
	shutdownCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	worker := webhooks.NewWorker(webhookStore, logger, nil)
	workerCtx, cancelWorker := context.WithCancel(shutdownCtx)
	var workerGroup sync.WaitGroup
	workerGroup.Add(1)
	go func() {
		defer workerGroup.Done()
		worker.Run(workerCtx)
	}()
	stopWorker := func() {
		cancelWorker()
		workerGroup.Wait()
	}
	defer stopWorker()

	return serveHTTP(shutdownCtx, server, listener, func() {
		stopWorker()
		closer.Close()
	}, logger)
}

func serveHTTP(ctx context.Context, server *http.Server, listener net.Listener, closeDatabase func(), logger *slog.Logger) error {
	if closeDatabase != nil {
		defer closeDatabase()
	}
	serverErrors := make(chan error, 1)
	go func() {
		logger.Info("server_started")
		serverErrors <- server.Serve(listener)
	}()

	select {
	case err := <-serverErrors:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
			return err
		}
		err := <-serverErrors
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
func provisionKey(args []string) error {
	return provisionKeyWithOutput(args, os.Stdout)
}

func provisionKeyWithOutput(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("provision-key", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	name := flags.String("name", "", "human-readable API key name")
	role := flags.String("role", "", "role: reader, writer, or admin")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *name == "" || *role == "" {
		return errors.New("provision-key requires --name and --role")
	}
	if output == nil {
		output = io.Discard
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	keyStore, _, closer, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer closer.Close()

	metadata, apiKey, err := auth.NewKeyManager(keyStore).Create(ctx, *name, auth.Role(*role), nil)
	if err != nil {
		return err
	}
	// The raw key is intentionally emitted once for secure operator capture.
	return json.NewEncoder(output).Encode(struct {
		auth.KeyMetadata
		APIKey string `json:"api_key"`
	}{KeyMetadata: metadata, APIKey: apiKey})
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		if err := runHealthcheck(os.Args[2:], os.Getenv, healthcheckClient()); err != nil {
			newJSONLogger(os.Stderr).Error("healthcheck_failed")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := migrateDatabase(os.Args[2:]); err != nil {
			logger := newJSONLogger(os.Stderr)
			if postgres.IsSchemaCompatibilityError(err) {
				logger.Error("migration_schema_incompatible", slog.String("reason", err.Error()))
			} else {
				logger.Error("migration_failed")
			}
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "provision-key" {
		if err := provisionKey(os.Args[2:]); err != nil {
			logger := newJSONLogger(os.Stderr)
			if postgres.IsSchemaCompatibilityError(err) {
				logger.Error("provision_key_schema_incompatible", slog.String("reason", err.Error()))
			} else {
				logger.Error("provision_key_failed")
			}
			os.Exit(1)
		}
		return
	}
	if err := runServer(); err != nil {
		logger := newJSONLogger(os.Stderr)
		var configErr ratelimit.ConfigError
		switch {
		case errors.As(err, &configErr):
			logger.Error("server_configuration_invalid", slog.String("reason", configErr.Error()))
		case postgres.IsSchemaCompatibilityError(err):
			logger.Error("server_schema_incompatible", slog.String("reason", err.Error()))
		default:
			logger.Error("server_failed")
		}
		os.Exit(1)
	}
}
