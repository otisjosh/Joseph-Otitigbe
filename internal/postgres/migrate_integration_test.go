package postgres

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func migrationTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL migration integration test skipped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	root, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect migration-test database: %v", err)
	}
	schema := fmt.Sprintf("atlas_migrate_%d", time.Now().UnixNano())
	quotedSchema := pgx.Identifier{schema}.Sanitize()
	if _, err := root.Exec(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		root.Close()
		t.Fatalf("create migration-test schema: %v", err)
	}

	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		_, _ = root.Exec(context.Background(), "DROP SCHEMA "+quotedSchema+" CASCADE")
		root.Close()
		t.Fatalf("parse migration-test database URL: %v", err)
	}
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = make(map[string]string)
	}
	config.ConnConfig.RuntimeParams["search_path"] = quotedSchema
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		_, _ = root.Exec(context.Background(), "DROP SCHEMA "+quotedSchema+" CASCADE")
		root.Close()
		t.Fatalf("create migration-test pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = root.Exec(cleanupCtx, "DROP SCHEMA "+quotedSchema+" CASCADE")
		root.Close()
	})
	return pool
}

func applyMigrationsThrough(t *testing.T, ctx context.Context, pool *pgxpool.Pool, maximum int64) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin pre-upgrade migration transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS atlas_schema_migrations (
		version bigint PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatalf("create pre-upgrade migration ledger: %v", err)
	}
	for _, migration := range migrations {
		if migration.version > maximum {
			break
		}
		sql, err := fs.ReadFile(migrationFiles, migration.up)
		if err != nil {
			t.Fatalf("read migration %d: %v", migration.version, err)
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply pre-upgrade migration %d: %v", migration.version, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO atlas_schema_migrations (version) VALUES ($1)`, migration.version); err != nil {
			t.Fatalf("record pre-upgrade migration %d: %v", migration.version, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit pre-upgrade migrations: %v", err)
	}
}

func migrationLedgerVersions(t *testing.T, ctx context.Context, pool *pgxpool.Pool) []int64 {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT version FROM atlas_schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("read migration ledger: %v", err)
	}
	defer rows.Close()

	versions := make([]int64, 0, len(migrations))
	for rows.Next() {
		var version int64
		if err := rows.Scan(&version); err != nil {
			t.Fatalf("scan migration ledger: %v", err)
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read migration ledger: %v", err)
	}
	return versions
}

func assertMigrationSQLNotApplied(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_indexes
		WHERE schemaname = current_schema()
			AND indexname = 'atlas_webhook_deliveries_retention_succeeded_idx'
	)`).Scan(&exists); err != nil {
		t.Fatalf("inspect migration 17 index: %v", err)
	}
	if exists {
		t.Fatal("migration 17 retention index exists after rejected preflight")
	}
}

func TestMigrateFreshDatabase(t *testing.T) {
	pool := migrationTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	result, err := Migrate(ctx, pool, DefaultMigrationOptions())
	if err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	if result.FromVersion != 0 {
		t.Fatalf("FromVersion = %d, want 0", result.FromVersion)
	}
	if result.ToVersion != LatestSchemaVersion {
		t.Fatalf("ToVersion = %d, want %d", result.ToVersion, LatestSchemaVersion)
	}
	if len(result.AppliedVersions) != len(migrations) {
		t.Fatalf("applied versions = %v, want %d versions", result.AppliedVersions, len(migrations))
	}
	if result.Duration <= 0 {
		t.Fatalf("Duration = %s, want positive duration", result.Duration)
	}
	if err := VerifySchema(ctx, pool); err != nil {
		t.Fatalf("VerifySchema() error = %v", err)
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	pool := migrationTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); err != nil {
		t.Fatalf("first Migrate() error = %v", err)
	}
	second, err := Migrate(ctx, pool, DefaultMigrationOptions())
	if err != nil {
		t.Fatalf("second Migrate() error = %v", err)
	}
	if second.FromVersion != LatestSchemaVersion || second.ToVersion != LatestSchemaVersion {
		t.Fatalf("second migration versions = %d -> %d, want %d -> %d", second.FromVersion, second.ToVersion, LatestSchemaVersion, LatestSchemaVersion)
	}
	if len(second.AppliedVersions) != 0 {
		t.Fatalf("second applied versions = %v, want none", second.AppliedVersions)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if count != len(migrations) {
		t.Fatalf("migration count = %d, want %d", count, len(migrations))
	}
}

func TestMigrateUpgradesExistingDatabaseAndPreservesData(t *testing.T) {
	pool := migrationTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	applyMigrationsThrough(t, ctx, pool, LatestSchemaVersion-1)
	store := NewStore(pool)
	record, err := store.Create(ctx, "Upgrade Probe", "upgrade-probe@example.test")
	if err != nil {
		t.Fatalf("create pre-upgrade record: %v", err)
	}

	result, err := Migrate(ctx, pool, DefaultMigrationOptions())
	if err != nil {
		t.Fatalf("upgrade Migrate() error = %v", err)
	}
	if result.FromVersion != LatestSchemaVersion-1 || result.ToVersion != LatestSchemaVersion {
		t.Fatalf("upgrade versions = %d -> %d, want %d -> %d", result.FromVersion, result.ToVersion, LatestSchemaVersion-1, LatestSchemaVersion)
	}
	if len(result.AppliedVersions) != 1 || result.AppliedVersions[0] != LatestSchemaVersion {
		t.Fatalf("upgrade applied versions = %v, want [%d]", result.AppliedVersions, LatestSchemaVersion)
	}
	got, err := store.Get(ctx, record.ID)
	if err != nil {
		t.Fatalf("get preserved record: %v", err)
	}
	if got.Email != record.Email {
		t.Fatalf("preserved record email = %q, want %q", got.Email, record.Email)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("count upgraded migrations: %v", err)
	}
	if count != len(migrations) {
		t.Fatalf("upgraded migration count = %d, want %d", count, len(migrations))
	}
}

func TestMigrateAcceptsOlderContiguousHistory(t *testing.T) {
	pool := migrationTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	applyMigrationsThrough(t, ctx, pool, LatestSchemaVersion-2)
	result, err := Migrate(ctx, pool, DefaultMigrationOptions())
	if err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	if result.FromVersion != LatestSchemaVersion-2 || result.ToVersion != LatestSchemaVersion {
		t.Fatalf("migration versions = %d -> %d, want %d -> %d", result.FromVersion, result.ToVersion, LatestSchemaVersion-2, LatestSchemaVersion)
	}
	if !slices.Equal(result.AppliedVersions, []int64{LatestSchemaVersion - 1, LatestSchemaVersion}) {
		t.Fatalf("applied versions = %v, want [%d %d]", result.AppliedVersions, LatestSchemaVersion-1, LatestSchemaVersion)
	}
	if err := VerifySchema(ctx, pool); err != nil {
		t.Fatalf("VerifySchema() error = %v", err)
	}
}

func TestMigrateRejectsMissingHistoricalVersionBeforeApplying(t *testing.T) {
	pool := migrationTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	applyMigrationsThrough(t, ctx, pool, LatestSchemaVersion-1)
	missing := LatestSchemaVersion - 2
	if _, err := pool.Exec(ctx, `DELETE FROM atlas_schema_migrations WHERE version = $1`, missing); err != nil {
		t.Fatalf("delete migration version %d: %v", missing, err)
	}
	before := migrationLedgerVersions(t, ctx, pool)

	if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); !errors.Is(err, ErrSchemaIncomplete) {
		t.Fatalf("Migrate() error = %v, want ErrSchemaIncomplete", err)
	}
	if after := migrationLedgerVersions(t, ctx, pool); !slices.Equal(before, after) {
		t.Fatalf("migration ledger changed after rejected preflight: before %v, after %v", before, after)
	}
	assertMigrationSQLNotApplied(t, ctx, pool)
}

func TestMigrateRejectsUnknownHistoricalVersionBeforeApplying(t *testing.T) {
	pool := migrationTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	applyMigrationsThrough(t, ctx, pool, LatestSchemaVersion-1)
	if _, err := pool.Exec(ctx, `INSERT INTO atlas_schema_migrations (version) VALUES (0)`); err != nil {
		t.Fatalf("insert unknown migration version: %v", err)
	}
	before := migrationLedgerVersions(t, ctx, pool)

	if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); !errors.Is(err, ErrSchemaUnknown) {
		t.Fatalf("Migrate() error = %v, want ErrSchemaUnknown", err)
	}
	if after := migrationLedgerVersions(t, ctx, pool); !slices.Equal(before, after) {
		t.Fatalf("migration ledger changed after rejected preflight: before %v, after %v", before, after)
	}
	assertMigrationSQLNotApplied(t, ctx, pool)
}

func TestMigratePreflightFailureLeavesSchemaAndLedgerUnchanged(t *testing.T) {
	pool := migrationTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	applyMigrationsThrough(t, ctx, pool, LatestSchemaVersion-1)
	if _, err := pool.Exec(ctx, `DELETE FROM atlas_schema_migrations WHERE version = $1`, LatestSchemaVersion-2); err != nil {
		t.Fatalf("delete historical migration version: %v", err)
	}
	before := migrationLedgerVersions(t, ctx, pool)
	beforeSchema, err := InspectSchema(ctx, pool)
	if err != nil {
		t.Fatalf("InspectSchema() before rejected preflight: %v", err)
	}

	if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); !errors.Is(err, ErrSchemaIncomplete) {
		t.Fatalf("Migrate() error = %v, want ErrSchemaIncomplete", err)
	}
	after := migrationLedgerVersions(t, ctx, pool)
	if !slices.Equal(before, after) {
		t.Fatalf("migration ledger changed after rejected preflight: before %v, after %v", before, after)
	}
	afterSchema, err := InspectSchema(ctx, pool)
	if err != nil {
		t.Fatalf("InspectSchema() after rejected preflight: %v", err)
	}
	if beforeSchema.CurrentVersion != afterSchema.CurrentVersion || !slices.Equal(beforeSchema.AppliedVersions, afterSchema.AppliedVersions) {
		t.Fatalf("schema state changed after rejected preflight: before %+v, after %+v", beforeSchema, afterSchema)
	}
	assertMigrationSQLNotApplied(t, ctx, pool)
}

func TestMigrateRejectsNewerSchema(t *testing.T) {
	pool := migrationTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO atlas_schema_migrations (version) VALUES ($1)`, LatestSchemaVersion+1); err != nil {
		t.Fatalf("insert newer migration version: %v", err)
	}
	if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("Migrate() error = %v, want ErrSchemaTooNew", err)
	}
}

func TestMigrateSerializesConcurrentRuns(t *testing.T) {
	pool := migrationTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const runners = 2
	start := make(chan struct{})
	errorsCh := make(chan error, runners)
	var group sync.WaitGroup
	for i := 0; i < runners; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			_, err := Migrate(ctx, pool, MigrationOptions{
				LockTimeout:      5 * time.Second,
				StatementTimeout: 10 * time.Second,
			})
			errorsCh <- err
		}()
	}
	close(start)
	group.Wait()
	close(errorsCh)
	for err := range errorsCh {
		if err != nil {
			t.Fatalf("concurrent Migrate() error = %v", err)
		}
	}
	if err := VerifySchema(ctx, pool); err != nil {
		t.Fatalf("VerifySchema() after concurrent migrations error = %v", err)
	}
	expected := make([]int64, 0, len(migrations))
	for _, migration := range migrations {
		expected = append(expected, migration.version)
	}
	if ledger := migrationLedgerVersions(t, ctx, pool); !slices.Equal(ledger, expected) {
		t.Fatalf("concurrent migration ledger = %v, want %v", ledger, expected)
	}
}

func TestMigrateLockTimeout(t *testing.T) {
	pool := migrationTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	holder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock holder: %v", err)
	}
	defer holder.Release()
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin lock holder transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(731246801)`); err != nil {
		t.Fatalf("acquire migration advisory lock: %v", err)
	}

	started := time.Now()
	_, err = Migrate(ctx, pool, MigrationOptions{
		LockTimeout:      100 * time.Millisecond,
		StatementTimeout: 5 * time.Second,
	})
	if err == nil {
		t.Fatal("Migrate() succeeded while migration lock was held, want lock timeout")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("Migrate() lock timeout took %s, want bounded wait", elapsed)
	}
}

func TestMigrationStatementTimeout(t *testing.T) {
	pool := migrationTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin statement-timeout transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := applyMigrationTimeouts(ctx, tx, MigrationOptions{
		LockTimeout:      time.Second,
		StatementTimeout: 50 * time.Millisecond,
	}); err != nil {
		t.Fatalf("apply migration timeouts: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_sleep(0.2)`); err == nil {
		t.Fatal("statement completed despite statement_timeout, want timeout error")
	}
}

func TestSchemaVerificationPolicy(t *testing.T) {
	t.Run("empty database", func(t *testing.T) {
		pool := migrationTestPool(t)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := VerifySchema(ctx, pool); !errors.Is(err, ErrSchemaNotInitialized) {
			t.Fatalf("VerifySchema() error = %v, want ErrSchemaNotInitialized", err)
		}
	})

	t.Run("supported schema", func(t *testing.T) {
		pool := migrationTestPool(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); err != nil {
			t.Fatalf("Migrate() error = %v", err)
		}
		if err := VerifySchema(ctx, pool); err != nil {
			t.Fatalf("VerifySchema() error = %v", err)
		}
	})

	t.Run("declared compatible future schema", func(t *testing.T) {
		pool := migrationTestPool(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); err != nil {
			t.Fatalf("Migrate() error = %v", err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO atlas_schema_migrations (version) VALUES ($1)`, CurrentSchemaCompatibility().Maximum); err != nil {
			t.Fatalf("insert compatible future migration version: %v", err)
		}
		if err := VerifySchema(ctx, pool); err != nil {
			t.Fatalf("VerifySchema() error = %v, want compatible future schema", err)
		}
	})

	t.Run("older schema", func(t *testing.T) {
		pool := migrationTestPool(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		applyMigrationsThrough(t, ctx, pool, LatestSchemaVersion-1)
		if err := VerifySchema(ctx, pool); !errors.Is(err, ErrSchemaTooOld) {
			t.Fatalf("VerifySchema() error = %v, want ErrSchemaTooOld", err)
		}
	})

	t.Run("newer schema", func(t *testing.T) {
		pool := migrationTestPool(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); err != nil {
			t.Fatalf("Migrate() error = %v", err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO atlas_schema_migrations (version) VALUES ($1)`, CurrentSchemaCompatibility().Maximum+1); err != nil {
			t.Fatalf("insert newer migration version: %v", err)
		}
		if err := VerifySchema(ctx, pool); !errors.Is(err, ErrSchemaTooNew) {
			t.Fatalf("VerifySchema() error = %v, want ErrSchemaTooNew", err)
		}
	})

	t.Run("incomplete schema history", func(t *testing.T) {
		pool := migrationTestPool(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); err != nil {
			t.Fatalf("Migrate() error = %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM atlas_schema_migrations WHERE version = $1`, LatestSchemaVersion-1); err != nil {
			t.Fatalf("delete migration version: %v", err)
		}
		if err := VerifySchema(ctx, pool); !errors.Is(err, ErrSchemaIncomplete) {
			t.Fatalf("VerifySchema() error = %v, want ErrSchemaIncomplete", err)
		}
	})

	t.Run("unknown schema history", func(t *testing.T) {
		pool := migrationTestPool(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); err != nil {
			t.Fatalf("Migrate() error = %v", err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO atlas_schema_migrations (version) VALUES (0)`); err != nil {
			t.Fatalf("insert unknown migration version: %v", err)
		}
		if err := VerifySchema(ctx, pool); !errors.Is(err, ErrSchemaUnknown) {
			t.Fatalf("VerifySchema() error = %v, want ErrSchemaUnknown", err)
		}
	})
}
