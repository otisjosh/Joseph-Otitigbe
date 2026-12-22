package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/otisjosh/Joseph-Otitigbe/internal/postgres"
)

func mainSchemaURL(t *testing.T) string {
	t.Helper()
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL application integration test skipped")
	}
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
	if _, err := pool.Exec(ctx, `INSERT INTO atlas_schema_migrations (version) VALUES ($1)`, postgres.LatestSchemaVersion+1); err != nil {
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
		databaseURL := mainSchemaURL(t)
		t.Setenv("DATABASE_URL", databaseURL)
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
		pool, err := postgres.Open(ctx, databaseURL)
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
		var before int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_schema_migrations`).Scan(&before); err != nil {
			pool.Close()
			t.Fatalf("count migrations before provisioning: %v", err)
		}
		pool.Close()

		t.Setenv("DATABASE_URL", databaseURL)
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

		pool, err = postgres.Open(ctx, databaseURL)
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
	t.Setenv("DATABASE_URL", databaseURL)
	t.Setenv("ATLAS_MIGRATION_TIMEOUT", "30s")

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
