package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/otisjosh/Joseph-Otitigbe/internal/postgres"
)

func mainAdminDatabaseURL(t *testing.T) string {
	t.Helper()
	databaseURL := os.Getenv("ATLAS_TEST_ADMIN_DATABASE_URL")
	if databaseURL == "" {
		databaseURL = os.Getenv("DATABASE_URL")
	}
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL application integration test skipped")
	}
	return databaseURL
}

func mainSchemaURL(t *testing.T) string {
	t.Helper()
	databaseURL := mainAdminDatabaseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect application-test database: %v", err)
	}
	schema := fmt.Sprintf("atlas_app_%d", time.Now().UnixNano())
	quotedSchema := pgx.Identifier{schema}.Sanitize()
	if _, err := root.Exec(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		root.Close()
		t.Fatalf("create application-test schema: %v", err)
	}
	migrationRole := testRoleSetting("ATLAS_MIGRATION_ROLE", "atlas_migrator")
	runtimeRole := testRoleSetting("ATLAS_RUNTIME_ROLE", "atlas_runtime")
	maintenanceRole := testRoleSetting("ATLAS_MAINTENANCE_ROLE", "atlas_maintenance")
	var maintenanceExists bool
	if err := root.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, maintenanceRole).Scan(&maintenanceExists); err != nil {
		root.Close()
		t.Fatalf("inspect maintenance role: %v", err)
	}
	if _, err := root.Exec(ctx, "REVOKE TEMPORARY, CREATE ON DATABASE "+pgx.Identifier{mainDatabaseName(t, databaseURL)}.Sanitize()+" FROM PUBLIC"); err != nil {
		root.Close()
		t.Fatalf("revoke public database privileges: %v", err)
	}
	statements := []string{
		"GRANT USAGE, CREATE ON SCHEMA " + quotedSchema + " TO " + pgx.Identifier{migrationRole}.Sanitize(),
		"GRANT USAGE ON SCHEMA " + quotedSchema + " TO " + pgx.Identifier{runtimeRole}.Sanitize(),
	}
	if maintenanceExists {
		// CI provisions the public schema before running package tests. Isolate the
		// per-test schema from that baseline so the maintenance command verifies only
		// the schema under test.
		maintenance := pgx.Identifier{maintenanceRole}.Sanitize()
		statements = append(statements,
			"GRANT USAGE ON SCHEMA "+quotedSchema+" TO "+maintenance,
			"REVOKE USAGE ON SCHEMA public FROM "+maintenance,
			"REVOKE USAGE ON SCHEMA public FROM PUBLIC",
			"REVOKE ALL PRIVILEGES ON ALL TABLES IN SCHEMA public FROM "+maintenance,
			"REVOKE ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA public FROM "+maintenance,
		)
	}
	for _, statement := range statements {
		if _, err := root.Exec(ctx, statement); err != nil {
			root.Close()
			t.Fatalf("grant application-test schema to role: %v", err)
		}
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = root.Exec(cleanupCtx, "DROP SCHEMA "+quotedSchema+" CASCADE")
		root.Close()
	})

	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatalf("parse application-test database URL: %v", err)
	}
	query := parsed.Query()
	query.Set("search_path", quotedSchema)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func testRoleSetting(key, fallback string) string {
	role := os.Getenv(key)
	if role == "" {
		return fallback
	}
	return role
}

func mainMigrationURL(t *testing.T, schemaURL string) string {
	t.Helper()
	return roleURL(t, schemaURL, testRoleSetting("ATLAS_MIGRATION_ROLE", "atlas_migrator"), os.Getenv("ATLAS_MIGRATION_PASSWORD"))
}

func mainRuntimeURL(t *testing.T, schemaURL string) string {
	t.Helper()
	return roleURL(t, schemaURL, testRoleSetting("ATLAS_RUNTIME_ROLE", "atlas_runtime"), os.Getenv("ATLAS_RUNTIME_PASSWORD"))
}

func mainMaintenanceURL(t *testing.T, schemaURL string) string {
	t.Helper()
	return roleURL(t, schemaURL, testRoleSetting("ATLAS_MAINTENANCE_ROLE", "atlas_maintenance"), os.Getenv("ATLAS_MAINTENANCE_PASSWORD"))
}

func roleURL(t *testing.T, schemaURL, role, password string) string {
	t.Helper()
	parsed, err := url.Parse(schemaURL)
	if err != nil {
		t.Fatalf("parse application-test database URL: %v", err)
	}
	parsed.User = url.UserPassword(role, password)
	return parsed.String()
}

func mainDatabaseName(t *testing.T, databaseURL string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatalf("parse application-test database URL: %v", err)
	}
	name := strings.TrimPrefix(parsed.Path, "/")
	if name == "" {
		t.Fatalf("application-test database URL has no database name")
	}
	return name
}

func setRuntimeEnvironment(t *testing.T, databaseURL, runtimeURL string) {
	t.Helper()
	t.Setenv("DATABASE_URL", runtimeURL)
	t.Setenv("ATLAS_DATABASE_SSL_MODE", postgres.DatabaseSSLModeDisable)
	t.Setenv("ATLAS_RUNTIME_ROLE", testRoleSetting("ATLAS_RUNTIME_ROLE", "atlas_runtime"))
	t.Setenv("ATLAS_MIGRATION_ROLE", testRoleSetting("ATLAS_MIGRATION_ROLE", "atlas_migrator"))
	t.Setenv("ATLAS_MAINTENANCE_ROLE", testRoleSetting("ATLAS_MAINTENANCE_ROLE", "atlas_maintenance"))
	t.Setenv("ATLAS_BOOTSTRAP_ROLE", testRoleSetting("ATLAS_BOOTSTRAP_ROLE", "postgres"))
	t.Setenv("ATLAS_DATABASE_NAME", mainDatabaseName(t, databaseURL))
}

func TestOpenDatabaseURLRejectsUninitializedSchema(t *testing.T) {
	databaseURL := mainSchemaURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, _, pool, err := openDatabaseURL(ctx, databaseURL)
	if err == nil {
		pool.Close()
		t.Fatal("openDatabaseURL() succeeded on an unmigrated schema, want error")
	}
	if !errors.Is(err, postgres.ErrSchemaNotInitialized) {
		t.Fatalf("openDatabaseURL() error = %v, want ErrSchemaNotInitialized", err)
	}
}

func TestOpenDatabaseURLAcceptsSupportedSchema(t *testing.T) {
	databaseURL := mainSchemaURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pool, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open migration pool: %v", err)
	}
	if _, err := postgres.Migrate(ctx, pool, postgres.DefaultMigrationOptions()); err != nil {
		pool.Close()
		t.Fatalf("migrate application-test schema: %v", err)
	}
	pool.Close()

	_, _, opened, err := openDatabaseURL(ctx, databaseURL)
	if err != nil {
		t.Fatalf("openDatabaseURL() error = %v", err)
	}
	opened.Close()
}

func TestOpenDatabaseURLWithTLSAppliesPoolConfig(t *testing.T) {
	databaseURL := mainSchemaURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	migrationPool, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open migration pool: %v", err)
	}
	if _, err := postgres.Migrate(ctx, migrationPool, postgres.DefaultMigrationOptions()); err != nil {
		migrationPool.Close()
		t.Fatalf("migrate application-test schema: %v", err)
	}
	migrationPool.Close()

	poolConfig := postgres.DefaultDatabasePoolConfig()
	poolConfig.MaxConns = 2
	poolConfig.MinConns = 0
	poolConfig.MaxConnLifetime = 10 * time.Minute
	poolConfig.MaxConnIdleTime = 2 * time.Minute
	poolConfig.HealthCheckPeriod = 10 * time.Second
	poolConfig.ConnectTimeout = 3 * time.Second
	_, _, opened, err := openDatabaseURLWithTLS(ctx, databaseURL, postgres.DatabaseTLSConfig{Mode: postgres.DatabaseSSLModeDisable}, poolConfig)
	if err != nil {
		t.Fatalf("openDatabaseURLWithTLS() error = %v", err)
	}
	defer opened.Close()
	got := opened.Config()
	if got.MaxConns != poolConfig.MaxConns || got.MinConns != poolConfig.MinConns || got.MaxConnLifetime != poolConfig.MaxConnLifetime || got.MaxConnIdleTime != poolConfig.MaxConnIdleTime || got.HealthCheckPeriod != poolConfig.HealthCheckPeriod || got.ConnConfig.ConnectTimeout != poolConfig.ConnectTimeout {
		t.Fatalf("runtime pool config = %+v, want %+v", got, poolConfig)
	}
}

func TestOpenDatabaseURLRejectsNewerSchema(t *testing.T) {
	databaseURL := mainSchemaURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pool, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open migration pool: %v", err)
	}
	if _, err := postgres.Migrate(ctx, pool, postgres.DefaultMigrationOptions()); err != nil {
		pool.Close()
		t.Fatalf("migrate application-test schema: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO atlas_schema_migrations (version) VALUES ($1)`, postgres.CurrentSchemaCompatibility().Maximum+1); err != nil {
		pool.Close()
		t.Fatalf("insert newer schema version: %v", err)
	}
	pool.Close()

	_, _, opened, err := openDatabaseURL(ctx, databaseURL)
	if err == nil {
		opened.Close()
		t.Fatal("openDatabaseURL() accepted a newer schema, want error")
	}
	if !errors.Is(err, postgres.ErrSchemaTooNew) {
		t.Fatalf("openDatabaseURL() error = %v, want ErrSchemaTooNew", err)
	}
}

func TestProvisionKeyDoesNotMigrate(t *testing.T) {
	t.Run("unmigrated schema", func(t *testing.T) {
		schemaURL := mainSchemaURL(t)
		setRuntimeEnvironment(t, schemaURL, mainRuntimeURL(t, schemaURL))
		var output bytes.Buffer
		err := provisionKeyWithOutput([]string{"--name", "test-admin", "--role", "admin"}, &output)
		if !errors.Is(err, postgres.ErrSchemaNotInitialized) {
			t.Fatalf("provisionKeyWithOutput() error = %v, want ErrSchemaNotInitialized", err)
		}
		if output.Len() != 0 {
			t.Fatalf("provisionKeyWithOutput() wrote output on failure: %q", output.String())
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		pool, err := postgres.Open(ctx, schemaURL)
		if err != nil {
			t.Fatalf("open verification pool: %v", err)
		}
		defer pool.Close()
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('atlas_schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
			t.Fatalf("inspect migration ledger: %v", err)
		}
		if exists {
			t.Fatal("provision-key created a migration ledger on an unmigrated schema")
		}
	})

	t.Run("migrated schema", func(t *testing.T) {
		schemaURL := mainSchemaURL(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		migrationPool, err := postgres.Open(ctx, mainMigrationURL(t, schemaURL))
		if err != nil {
			t.Fatalf("open migration pool: %v", err)
		}
		if _, err := postgres.Migrate(ctx, migrationPool, postgres.DefaultMigrationOptions()); err != nil {
			migrationPool.Close()
			t.Fatalf("migrate application-test schema: %v", err)
		}
		if err := postgres.ReconcileRuntimePrivileges(ctx, migrationPool, testRoleSetting("ATLAS_RUNTIME_ROLE", "atlas_runtime")); err != nil {
			migrationPool.Close()
			t.Fatalf("reconcile runtime privileges: %v", err)
		}
		var before int
		if err := migrationPool.QueryRow(ctx, `SELECT count(*) FROM atlas_schema_migrations`).Scan(&before); err != nil {
			migrationPool.Close()
			t.Fatalf("count migrations before provisioning: %v", err)
		}
		migrationPool.Close()

		setRuntimeEnvironment(t, schemaURL, mainRuntimeURL(t, schemaURL))
		var output bytes.Buffer
		if err := provisionKeyWithOutput([]string{"--name", "test-admin", "--role", "admin"}, &output); err != nil {
			t.Fatalf("provisionKeyWithOutput() error = %v", err)
		}
		var result struct {
			APIKey string `json:"api_key"`
		}
		if err := json.Unmarshal(output.Bytes(), &result); err != nil {
			t.Fatalf("decode provisioned key: %v", err)
		}
		if result.APIKey == "" {
			t.Fatal("provisionKeyWithOutput() returned an empty API key")
		}

		pool, err := postgres.Open(ctx, schemaURL)
		if err != nil {
			t.Fatalf("reopen verification pool: %v", err)
		}
		defer pool.Close()
		var after int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_schema_migrations`).Scan(&after); err != nil {
			t.Fatalf("count migrations after provisioning: %v", err)
		}
		if after != before {
			t.Fatalf("migration count changed from %d to %d after provision-key", before, after)
		}
	})
}

func TestMigrateDatabaseCommand(t *testing.T) {
	databaseURL := mainSchemaURL(t)
	t.Setenv("ATLAS_MIGRATION_DATABASE_URL", mainMigrationURL(t, databaseURL))
	t.Setenv("ATLAS_DATABASE_SSL_MODE", postgres.DatabaseSSLModeDisable)
	t.Setenv("ATLAS_MIGRATION_ROLE", testRoleSetting("ATLAS_MIGRATION_ROLE", "atlas_migrator"))
	t.Setenv("ATLAS_RUNTIME_ROLE", testRoleSetting("ATLAS_RUNTIME_ROLE", "atlas_runtime"))
	t.Setenv("ATLAS_MAINTENANCE_ROLE", testRoleSetting("ATLAS_MAINTENANCE_ROLE", "atlas_maintenance"))
	t.Setenv("ATLAS_DATABASE_NAME", mainDatabaseName(t, databaseURL))
	t.Setenv("ATLAS_MIGRATION_TIMEOUT", "30s")
	t.Setenv("ATLAS_DB_POOL_MAX_CONNS", "2")

	if err := migrateDatabase(nil); err != nil {
		t.Fatalf("first migrateDatabase() error = %v", err)
	}
	if err := migrateDatabase(nil); err != nil {
		t.Fatalf("second migrateDatabase() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open migrated verification pool: %v", err)
	}
	defer pool.Close()
	state, err := postgres.InspectSchema(ctx, pool)
	if err != nil {
		t.Fatalf("InspectSchema() error = %v", err)
	}
	if state.CurrentVersion != postgres.LatestSchemaVersion {
		t.Fatalf("schema version = %d, want %d", state.CurrentVersion, postgres.LatestSchemaVersion)
	}
}

func TestWebhookRetentionCommand(t *testing.T) {
	if os.Getenv("ATLAS_MAINTENANCE_PASSWORD") == "" {
		t.Skip("ATLAS_MAINTENANCE_PASSWORD is not set; maintenance command integration test skipped")
	}
	databaseURL := mainSchemaURL(t)
	maintenanceRole := testRoleSetting("ATLAS_MAINTENANCE_ROLE", "atlas_maintenance")
	adminPool, err := pgxpool.New(context.Background(), mainAdminDatabaseURL(t))
	if err != nil {
		t.Fatalf("connect maintenance-role test database: %v", err)
	}
	defer adminPool.Close()
	var roleExists bool
	if err := adminPool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, maintenanceRole).Scan(&roleExists); err != nil {
		t.Fatalf("inspect maintenance role: %v", err)
	}
	if !roleExists {
		t.Skip("maintenance role does not exist; maintenance command integration test skipped")
	}

	t.Setenv("ATLAS_MIGRATION_DATABASE_URL", mainMigrationURL(t, databaseURL))
	t.Setenv("ATLAS_MAINTENANCE_DATABASE_URL", mainMaintenanceURL(t, databaseURL))
	t.Setenv("ATLAS_DATABASE_SSL_MODE", postgres.DatabaseSSLModeDisable)
	t.Setenv("ATLAS_MIGRATION_ROLE", testRoleSetting("ATLAS_MIGRATION_ROLE", "atlas_migrator"))
	t.Setenv("ATLAS_RUNTIME_ROLE", testRoleSetting("ATLAS_RUNTIME_ROLE", "atlas_runtime"))
	t.Setenv("ATLAS_MAINTENANCE_ROLE", maintenanceRole)
	t.Setenv("ATLAS_BOOTSTRAP_ROLE", testRoleSetting("ATLAS_BOOTSTRAP_ROLE", "postgres"))
	t.Setenv("ATLAS_DATABASE_NAME", mainDatabaseName(t, databaseURL))
	t.Setenv("ATLAS_MIGRATION_TIMEOUT", "30s")
	t.Setenv("ATLAS_DB_POOL_MAX_CONNS", "2")

	if err := migrateDatabase(nil); err != nil {
		t.Fatalf("migrateDatabase() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	migrationPool, err := pgxpool.New(ctx, mainMigrationURL(t, databaseURL))
	if err != nil {
		t.Fatalf("connect migration test database: %v", err)
	}
	defer migrationPool.Close()
	var endpointID int64
	if err := migrationPool.QueryRow(ctx, `INSERT INTO atlas_webhook_endpoints (name, url, secret, event_types)
		VALUES ('retention-command', 'https://example.test/retention-command', 'secret', ARRAY['record.created']) RETURNING id`).Scan(&endpointID); err != nil {
		t.Fatalf("insert retention command endpoint: %v", err)
	}
	if _, err := migrationPool.Exec(ctx, `INSERT INTO atlas_webhook_deliveries
		(endpoint_id, event_id, event_type, payload, status, delivered_at, updated_at)
		VALUES ($1, 'retention-command-old', 'record.created', '{}'::jsonb, 'succeeded', now() - interval '91 days', now() - interval '91 days')`, endpointID); err != nil {
		t.Fatalf("insert retention command delivery: %v", err)
	}
	if err := webhookRetention(nil); err != nil {
		t.Fatalf("webhookRetention() error = %v", err)
	}
	var remaining int
	if err := migrationPool.QueryRow(ctx, `SELECT count(*) FROM atlas_webhook_deliveries`).Scan(&remaining); err != nil {
		t.Fatalf("count deliveries after maintenance command: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("delivery count after maintenance command = %d, want 0", remaining)
	}
}

func TestLoadMigrationTimeout(t *testing.T) {
	tests := []struct {
		name      string
		value     string
		want      time.Duration
		wantError bool
	}{
		{name: "default", want: 10 * time.Minute},
		{name: "custom", value: "2m", want: 2 * time.Minute},
		{name: "invalid", value: "soon", wantError: true},
		{name: "too short", value: "1ms", wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			timeout, err := loadMigrationTimeout(func(key string) string {
				if key == "ATLAS_MIGRATION_TIMEOUT" {
					return tt.value
				}
				return ""
			})
			if tt.wantError {
				if err == nil {
					t.Fatal("loadMigrationTimeout() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("loadMigrationTimeout() error = %v", err)
			}
			if timeout != tt.want {
				t.Fatalf("loadMigrationTimeout() = %s, want %s", timeout, tt.want)
			}
		})
	}
}
