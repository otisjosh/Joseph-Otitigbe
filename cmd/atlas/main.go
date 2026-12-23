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

func startMetricsServer(addr string, handler http.Handler, logger *slog.Logger) (func(), error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("%w: ATLAS_METRICS_ADDR could not be bound: %v", observability.ErrMetricsConfig, err)
	}
	server := newServer(addr, handler)
	server.ErrorLog = log.New(safeHTTPErrorWriter{logger: logger}, "", 0)
	done := make(chan struct{})
	go func() {
		defer close(done)
		logger.Info("metrics_server_started")
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics_server_failed")
		}
	}()
	return func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
		<-done
		logger.Info("metrics_server_stopped")
	}, nil
}

func loadDatabaseURL(getenv func(string) string) (string, error) {
	return loadDatabaseURLSetting(getenv, "DATABASE_URL")
}

func loadMigrationDatabaseURL(getenv func(string) string) (string, error) {
	return loadDatabaseURLSetting(getenv, "ATLAS_MIGRATION_DATABASE_URL")
}

func loadMaintenanceDatabaseURL(getenv func(string) string) (string, error) {
	return loadDatabaseURLSetting(getenv, "ATLAS_MAINTENANCE_DATABASE_URL")
}

func loadBootstrapDatabaseURL(getenv func(string) string) (string, error) {
	return loadDatabaseURLSetting(getenv, "ATLAS_BOOTSTRAP_DATABASE_URL")
}

func loadDatabaseURLSetting(getenv func(string) string, key string) (string, error) {
	databaseURL := strings.TrimSpace(getenv(key))
	if databaseURL == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	if _, err := pgxpool.ParseConfig(databaseURL); err != nil {
		return "", fmt.Errorf("%s is invalid", key)
	}
	return databaseURL, nil
}

func loadDatabaseTLS(getenv func(string) string) (postgres.DatabaseTLSConfig, error) {
	return postgres.LoadDatabaseTLSConfig(getenv)
}

func loadDatabasePool(getenv func(string) string) (postgres.DatabasePoolConfig, error) {
	return postgres.LoadDatabasePoolConfig(getenv)
}

func loadRoleSetting(getenv func(string) string, key, fallback string) (string, error) {
	role := strings.TrimSpace(getenv(key))
	if role == "" {
		role = fallback
	}
	if err := postgres.ValidateRoleName(role); err != nil {
		return "", fmt.Errorf("%s must be a simple PostgreSQL role name", key)
	}
	return role, nil
}

func loadDatabaseName(getenv func(string) string) (string, error) {
	name := strings.TrimSpace(getenv("ATLAS_DATABASE_NAME"))
	if name == "" {
		name = "atlas"
	}
	if strings.ContainsRune(name, '\x00') {
		return "", errors.New("ATLAS_DATABASE_NAME is invalid")
	}
	return name, nil
}

func loadMaintenanceRole(getenv func(string) string) (string, error) {
	return loadRoleSetting(getenv, "ATLAS_MAINTENANCE_ROLE", "atlas_maintenance")
}

func loadProvisionMode(getenv func(string) string) (postgres.ProvisionMode, error) {
	switch strings.TrimSpace(getenv("ATLAS_PROVISION_MODE")) {
	case "", string(postgres.ProvisionFresh):
		return postgres.ProvisionFresh, nil
	case string(postgres.ProvisionUpgrade):
		return postgres.ProvisionUpgrade, nil
	default:
		return "", errors.New("ATLAS_PROVISION_MODE must be fresh or upgrade")
	}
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
	tlsConfig, err := loadDatabaseTLS(os.Getenv)
	if err != nil {
		return nil, nil, nil, err
	}
	poolConfig, err := loadDatabasePool(os.Getenv)
	if err != nil {
		return nil, nil, nil, err
	}
	return openRuntimeDatabase(ctx, databaseURL, tlsConfig, poolConfig)
}

func openRuntimeDatabase(ctx context.Context, databaseURL string, tlsConfig postgres.DatabaseTLSConfig, poolConfig postgres.DatabasePoolConfig) (*postgres.KeyStore, *postgres.Store, *pgxpool.Pool, error) {
	keyStore, store, pool, err := openDatabaseURLWithTLS(ctx, databaseURL, tlsConfig, poolConfig)
	if err != nil {
		return nil, nil, nil, err
	}
	runtimeRole, err := loadRoleSetting(os.Getenv, "ATLAS_RUNTIME_ROLE", "atlas_runtime")
	if err != nil {
		pool.Close()
		return nil, nil, nil, err
	}
	migrationRole, err := loadRoleSetting(os.Getenv, "ATLAS_MIGRATION_ROLE", "atlas_migrator")
	if err != nil {
		pool.Close()
		return nil, nil, nil, err
	}
	bootstrapRole, err := loadRoleSetting(os.Getenv, "ATLAS_BOOTSTRAP_ROLE", "atlas")
	if err != nil {
		pool.Close()
		return nil, nil, nil, err
	}
	maintenanceRole, err := loadMaintenanceRole(os.Getenv)
	if err != nil {
		pool.Close()
		return nil, nil, nil, err
	}
	databaseName, err := loadDatabaseName(os.Getenv)
	if err != nil {
		pool.Close()
		return nil, nil, nil, err
	}
	if err := postgres.ValidateProvisionRoles(bootstrapRole, migrationRole, runtimeRole, maintenanceRole); err != nil {
		pool.Close()
		return nil, nil, nil, err
	}
	if err := postgres.VerifyRuntimePrivileges(ctx, pool, postgres.RuntimePrivilegeOptions{
		Role:          runtimeRole,
		Database:      databaseName,
		MigrationRole: migrationRole,
		BootstrapRole: bootstrapRole,
	}); err != nil {
		pool.Close()
		return nil, nil, nil, fmt.Errorf("verify runtime privileges: %w", err)
	}
	return keyStore, store, pool, nil
}

func openDatabaseURL(ctx context.Context, databaseURL string) (*postgres.KeyStore, *postgres.Store, *pgxpool.Pool, error) {
	return openDatabaseURLWithTLS(ctx, databaseURL, postgres.DatabaseTLSConfig{Mode: postgres.DatabaseSSLModeDisable}, postgres.DefaultDatabasePoolConfig())
}

func openDatabaseURLWithTLS(ctx context.Context, databaseURL string, tlsConfig postgres.DatabaseTLSConfig, poolConfig postgres.DatabasePoolConfig) (*postgres.KeyStore, *postgres.Store, *pgxpool.Pool, error) {
	pool, err := postgres.OpenWithTLS(ctx, databaseURL, tlsConfig, poolConfig)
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

	databaseURL, err := loadMigrationDatabaseURL(os.Getenv)
	if err != nil {
		return err
	}
	tlsConfig, err := loadDatabaseTLS(os.Getenv)
	if err != nil {
		return err
	}
	poolConfig, err := loadDatabasePool(os.Getenv)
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
	migrationRole, err := loadRoleSetting(os.Getenv, "ATLAS_MIGRATION_ROLE", "atlas_migrator")
	if err != nil {
		return err
	}
	runtimeRole, err := loadRoleSetting(os.Getenv, "ATLAS_RUNTIME_ROLE", "atlas_runtime")
	if err != nil {
		return err
	}
	bootstrapRole, err := loadRoleSetting(os.Getenv, "ATLAS_BOOTSTRAP_ROLE", "atlas")
	if err != nil {
		return err
	}
	maintenanceRole, err := loadMaintenanceRole(os.Getenv)
	if err != nil {
		return err
	}
	databaseName, err := loadDatabaseName(os.Getenv)
	if err != nil {
		return err
	}
	if err := postgres.ValidateProvisionRoles(bootstrapRole, migrationRole, runtimeRole, maintenanceRole); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	pool, err := postgres.OpenWithTLS(ctx, databaseURL, tlsConfig, poolConfig)
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := postgres.VerifyMigrationPrivileges(ctx, pool, postgres.MigrationPrivilegeOptions{
		Role:     migrationRole,
		Database: databaseName,
	}); err != nil {
		return err
	}
	result, err := postgres.Migrate(ctx, pool, options)
	if err != nil {
		return err
	}
	if err := postgres.ReconcileRuntimePrivileges(ctx, pool, runtimeRole); err != nil {
		return fmt.Errorf("reconcile runtime privileges: %w", err)
	}
	maintenanceExists, err := postgres.RoleExists(ctx, pool, maintenanceRole)
	if err != nil {
		return fmt.Errorf("inspect maintenance role: %w", err)
	}
	if maintenanceExists {
		if err := postgres.ReconcileMaintenancePrivileges(ctx, pool, maintenanceRole); err != nil {
			return fmt.Errorf("reconcile maintenance privileges: %w", err)
		}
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

func dbCheck(args []string) error {
	flags := flag.NewFlagSet("db-check", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("db-check does not accept positional arguments")
	}
	databaseURL, err := loadDatabaseURL(os.Getenv)
	if err != nil {
		return err
	}
	tlsConfig, err := loadDatabaseTLS(os.Getenv)
	if err != nil {
		return err
	}
	poolConfig, err := loadDatabasePool(os.Getenv)
	if err != nil {
		return err
	}
	runtimeRole, err := loadRoleSetting(os.Getenv, "ATLAS_RUNTIME_ROLE", "atlas_runtime")
	if err != nil {
		return err
	}
	migrationRole, err := loadRoleSetting(os.Getenv, "ATLAS_MIGRATION_ROLE", "atlas_migrator")
	if err != nil {
		return err
	}
	bootstrapRole, err := loadRoleSetting(os.Getenv, "ATLAS_BOOTSTRAP_ROLE", "atlas")
	if err != nil {
		return err
	}
	maintenanceRole, err := loadMaintenanceRole(os.Getenv)
	if err != nil {
		return err
	}
	databaseName, err := loadDatabaseName(os.Getenv)
	if err != nil {
		return err
	}
	if err := postgres.ValidateProvisionRoles(bootstrapRole, migrationRole, runtimeRole, maintenanceRole); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool, err := postgres.OpenWithTLS(ctx, databaseURL, tlsConfig, poolConfig)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := postgres.VerifySchema(ctx, pool); err != nil {
		return fmt.Errorf("verify database schema: %w", err)
	}
	if err := postgres.VerifyRuntimePrivileges(ctx, pool, postgres.RuntimePrivilegeOptions{
		Role:          runtimeRole,
		Database:      databaseName,
		MigrationRole: migrationRole,
		BootstrapRole: bootstrapRole,
	}); err != nil {
		return fmt.Errorf("verify runtime privileges: %w", err)
	}
	return nil
}

func webhookRetention(args []string) error {
	flags := flag.NewFlagSet("webhook-retention", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("webhook-retention does not accept positional arguments")
	}
	databaseURL, err := loadMaintenanceDatabaseURL(os.Getenv)
	if err != nil {
		return err
	}
	tlsConfig, err := loadDatabaseTLS(os.Getenv)
	if err != nil {
		return err
	}
	poolConfig, err := loadDatabasePool(os.Getenv)
	if err != nil {
		return err
	}
	config, err := postgres.LoadWebhookRetentionConfig(os.Getenv)
	if err != nil {
		return err
	}
	maintenanceRole, err := loadMaintenanceRole(os.Getenv)
	if err != nil {
		return err
	}
	runtimeRole, err := loadRoleSetting(os.Getenv, "ATLAS_RUNTIME_ROLE", "atlas_runtime")
	if err != nil {
		return err
	}
	migrationRole, err := loadRoleSetting(os.Getenv, "ATLAS_MIGRATION_ROLE", "atlas_migrator")
	if err != nil {
		return err
	}
	bootstrapRole, err := loadRoleSetting(os.Getenv, "ATLAS_BOOTSTRAP_ROLE", "atlas")
	if err != nil {
		return err
	}
	databaseName, err := loadDatabaseName(os.Getenv)
	if err != nil {
		return err
	}
	if err := postgres.ValidateProvisionRoles(bootstrapRole, migrationRole, runtimeRole, maintenanceRole); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), config.Timeout)
	defer cancel()
	pool, err := postgres.OpenWithTLS(ctx, databaseURL, tlsConfig, poolConfig)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := postgres.VerifySchema(ctx, pool); err != nil {
		return fmt.Errorf("verify database schema: %w", err)
	}
	if err := postgres.VerifyMaintenancePrivileges(ctx, pool, postgres.MaintenancePrivilegeOptions{
		Role:     maintenanceRole,
		Database: databaseName,
	}); err != nil {
		return fmt.Errorf("verify maintenance privileges: %w", err)
	}
	result, err := postgres.CleanupWebhookDeliveries(ctx, pool, postgres.WebhookRetentionOptions{
		BatchSize:  config.BatchSize,
		MaxBatches: config.MaxBatches,
	})
	if err != nil {
		return err
	}
	logWebhookRetentionCompletion(newJSONLogger(os.Stderr), result, config)
	return nil
}

func logWebhookRetentionCompletion(logger *slog.Logger, result postgres.WebhookRetentionResult, config postgres.WebhookRetentionConfig) {
	logger.Info("webhook_retention_completed",
		slog.Int("execution_count", 1),
		slog.String("outcome", "success"),
		slog.Bool("limit_reached", result.LimitReached),
		slog.Int64("succeeded_deleted", result.SucceededDeleted),
		slog.Int64("failed_deleted", result.FailedDeleted),
		slog.Int64("total_deleted", result.TotalDeleted()),
		slog.Int("batches", result.Batches),
		slog.Int64("duration_ms", result.Duration.Milliseconds()),
	)
	if result.LimitReached {
		logger.Warn("webhook_retention_batch_limit_reached",
			slog.Int("execution_count", 1),
			slog.String("outcome", "success"),
			slog.Bool("limit_reached", true),
			slog.Int("max_batches", config.MaxBatches),
			slog.Int("batch_size", config.BatchSize),
		)
	}
}

func provisionDatabase(args []string) error {
	flags := flag.NewFlagSet("provision", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("provision does not accept positional arguments")
	}
	databaseURL, err := loadBootstrapDatabaseURL(os.Getenv)
	if err != nil {
		return err
	}
	tlsConfig, err := loadDatabaseTLS(os.Getenv)
	if err != nil {
		return err
	}
	poolConfig, err := loadDatabasePool(os.Getenv)
	if err != nil {
		return err
	}
	mode, err := loadProvisionMode(os.Getenv)
	if err != nil {
		return err
	}
	bootstrapRole, err := loadRoleSetting(os.Getenv, "ATLAS_BOOTSTRAP_ROLE", "atlas")
	if err != nil {
		return err
	}
	migrationRole, err := loadRoleSetting(os.Getenv, "ATLAS_MIGRATION_ROLE", "atlas_migrator")
	if err != nil {
		return err
	}
	runtimeRole, err := loadRoleSetting(os.Getenv, "ATLAS_RUNTIME_ROLE", "atlas_runtime")
	if err != nil {
		return err
	}
	maintenanceRole, err := loadMaintenanceRole(os.Getenv)
	if err != nil {
		return err
	}
	databaseName, err := loadDatabaseName(os.Getenv)
	if err != nil {
		return err
	}
	if err := postgres.ValidateProvisionRoles(bootstrapRole, migrationRole, runtimeRole, maintenanceRole); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := postgres.OpenWithTLS(ctx, databaseURL, tlsConfig, poolConfig)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := postgres.Provision(ctx, pool, postgres.ProvisionOptions{
		Mode:                mode,
		BootstrapRole:       bootstrapRole,
		MigrationRole:       migrationRole,
		RuntimeRole:         runtimeRole,
		MaintenanceRole:     maintenanceRole,
		MigrationPassword:   os.Getenv("ATLAS_MIGRATION_PASSWORD"),
		RuntimePassword:     os.Getenv("ATLAS_RUNTIME_PASSWORD"),
		MaintenancePassword: os.Getenv("ATLAS_MAINTENANCE_PASSWORD"),
		DatabaseName:        databaseName,
	}); err != nil {
		return err
	}
	newJSONLogger(os.Stderr).Info("provision_completed", slog.String("mode", string(mode)))
	return nil
}

func routes(keyStore *postgres.KeyStore, recordStore *postgres.Store, webhookStore *postgres.WebhookStore, pinger observability.Pinger, logger *slog.Logger, limiter *ratelimit.Limiter, auditor auth.AuthenticationAuditor, clientIP auth.ClientIPResolver) http.Handler {
	return routesWithMetrics(keyStore, recordStore, webhookStore, pinger, logger, limiter, auditor, clientIP, nil)
}

func routesWithMetrics(keyStore *postgres.KeyStore, recordStore *postgres.Store, webhookStore *postgres.WebhookStore, pinger observability.Pinger, logger *slog.Logger, limiter *ratelimit.Limiter, auditor auth.AuthenticationAuditor, clientIP auth.ClientIPResolver, metrics *observability.Metrics) http.Handler {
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
		handler = auth.MiddlewareWithLimiterAndAuditorAndClientIP(keyStore, mux, limiter, auditor, clientIP)
	case limiter != nil:
		handler = auth.MiddlewareWithLimiterAndAuditorAndClientIP(keyStore, mux, limiter, nil, clientIP)
	case auditor != nil:
		handler = auth.MiddlewareWithLimiterAndAuditorAndClientIP(keyStore, mux, nil, auditor, clientIP)
	default:
		handler = auth.MiddlewareWithLimiterAndAuditorAndClientIP(keyStore, mux, nil, nil, clientIP)
	}
	if limiter != nil {
		handler = limiter.Middleware(handler)
	}
	return observability.RequestLoggingWithMetrics(logger, handler, metrics)
}

func runServer() error {
	databaseURL, err := loadDatabaseURL(os.Getenv)
	if err != nil {
		return err
	}
	tlsConfig, err := loadDatabaseTLS(os.Getenv)
	if err != nil {
		return err
	}
	poolConfig, err := loadDatabasePool(os.Getenv)
	if err != nil {
		return err
	}
	metricsConfig, err := observability.LoadMetricsConfig(os.Getenv)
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
	workerConfig, err := webhooks.LoadWorkerConfig(os.Getenv)
	if err != nil {
		return err
	}

	startupCtx, cancelStartup := context.WithTimeout(context.Background(), 20*time.Second)
	keyStore, recordStore, closer, err := openRuntimeDatabase(startupCtx, databaseURL, tlsConfig, poolConfig)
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
	shutdownCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var metricSet *observability.Metrics
	if metricsConfig.Enabled() {
		metricSet = observability.NewMetrics()
		metricSet.RegisterDatabasePool(closer)
	}
	auditor := auth.NewBoundedAuthenticationAuditor(keyStore.AuditStore(), auth.DefaultAuthenticationAuditInterval, auth.DefaultAuthenticationAuditMaxIdentities)
	webhookStore := postgres.NewWebhookStore(closer)
	if metricSet != nil {
		metricSet.StartWebhookQueueCollector(shutdownCtx, webhookStore, metricsConfig.QueueRefreshInterval, logger)
	}
	clientIP := httpsConfig.ClientIPResolver()
	handler := security.Headers(httpsConfig, security.RequireHTTPS(httpsConfig, routesWithMetrics(keyStore, recordStore, webhookStore, closer, logger, limiter, auditor, clientIP, metricSet)))
	server := newServer(addr, handler)
	server.ErrorLog = log.New(safeHTTPErrorWriter{logger: logger}, "", 0)

	worker, err := webhooks.NewWorkerWithConfig(webhookStore, logger, nil, workerConfig)
	if err != nil {
		return err
	}
	if metricSet != nil {
		worker.SetMetrics(metricSet)
	}
	workerCtx, cancelWorker := context.WithCancel(shutdownCtx)
	var workerGroup sync.WaitGroup
	workerGroup.Add(1)
	go func() {
		defer workerGroup.Done()
		worker.Run(workerCtx)
	}()
	var stopWorkerOnce sync.Once
	stopWorker := func() {
		stopWorkerOnce.Do(func() {
			cancelWorker()
			workerGroup.Wait()
		})
	}
	defer stopWorker()

	if metricSet != nil {
		stopMetrics, err := startMetricsServer(metricsConfig.Addr, metricSet.Handler(metricsConfig.Token), logger)
		if err != nil {
			stopWorker()
			closer.Close()
			return err
		}
		defer stopMetrics()
	}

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
			} else if postgres.IsTLSConfigError(err) || postgres.IsPoolConfigError(err) {
				logger.Error("migration_configuration_invalid", slog.String("reason", err.Error()))
			} else if postgres.IsPrivilegeError(err) {
				logger.Error("migration_privileges_invalid")
			} else {
				logger.Error("migration_failed")
			}
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "webhook-retention" {
		if err := webhookRetention(os.Args[2:]); err != nil {
			logger := newJSONLogger(os.Stderr)
			switch {
			case postgres.IsSchemaCompatibilityError(err):
				logger.Error("webhook_retention_schema_incompatible", slog.Int("execution_count", 1), slog.String("outcome", "failed"), slog.String("reason", err.Error()))
			case postgres.IsTLSConfigError(err), postgres.IsPoolConfigError(err), postgres.IsWebhookRetentionConfigError(err):
				logger.Error("webhook_retention_configuration_invalid", slog.Int("execution_count", 1), slog.String("outcome", "failed"), slog.String("reason", err.Error()))
			case postgres.IsPrivilegeError(err):
				logger.Error("webhook_retention_privileges_invalid", slog.Int("execution_count", 1), slog.String("outcome", "failed"))
			default:
				logger.Error("webhook_retention_failed", slog.Int("execution_count", 1), slog.String("outcome", "failed"))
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
			} else if postgres.IsTLSConfigError(err) || postgres.IsPoolConfigError(err) {
				logger.Error("provision_key_configuration_invalid", slog.String("reason", err.Error()))
			} else if postgres.IsPrivilegeError(err) {
				logger.Error("provision_key_runtime_privileges_invalid")
			} else {
				logger.Error("provision_key_failed")
			}
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "db-check" {
		if err := dbCheck(os.Args[2:]); err != nil {
			logger := newJSONLogger(os.Stderr)
			if postgres.IsSchemaCompatibilityError(err) {
				logger.Error("database_schema_incompatible", slog.String("reason", err.Error()))
			} else if postgres.IsTLSConfigError(err) || postgres.IsPoolConfigError(err) {
				logger.Error("database_configuration_invalid", slog.String("reason", err.Error()))
			} else if postgres.IsPrivilegeError(err) {
				logger.Error("database_acl_check_failed")
			} else {
				logger.Error("database_check_failed")
			}
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "provision" {
		if err := provisionDatabase(os.Args[2:]); err != nil {
			logger := newJSONLogger(os.Stderr)
			if postgres.IsTLSConfigError(err) || postgres.IsPoolConfigError(err) {
				logger.Error("provision_configuration_invalid", slog.String("reason", err.Error()))
			} else if postgres.IsPrivilegeError(err) {
				logger.Error("provision_privileges_invalid")
			} else {
				logger.Error("provision_failed")
			}
			os.Exit(1)
		}
		return
	}
	if err := runServer(); err != nil {
		logger := newJSONLogger(os.Stderr)
		var configErr ratelimit.ConfigError
		var workerConfigErr webhooks.WorkerConfigError
		switch {
		case errors.As(err, &configErr):
			logger.Error("server_configuration_invalid", slog.String("reason", configErr.Error()))
		case errors.As(err, &workerConfigErr):
			logger.Error("server_configuration_invalid", slog.String("reason", workerConfigErr.Error()))
		case observability.IsMetricsConfigError(err):
			logger.Error("server_configuration_invalid", slog.String("reason", err.Error()))
		case postgres.IsTLSConfigError(err) || postgres.IsPoolConfigError(err):
			logger.Error("server_configuration_invalid", slog.String("reason", err.Error()))
		case postgres.IsSchemaCompatibilityError(err):
			logger.Error("server_schema_incompatible", slog.String("reason", err.Error()))
		case postgres.IsPrivilegeError(err):
			logger.Error("server_runtime_privileges_invalid")
		default:
			logger.Error("server_failed")
		}
		os.Exit(1)
	}
}
