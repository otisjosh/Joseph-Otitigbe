package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/otisjosh/Joseph-Otitigbe/internal/records"
)

var testEmailCounter atomic.Uint64

func integrationPool(t *testing.T) (*pgxpool.Pool, *Store) {
	t.Helper()
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL integration test skipped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(pool.Close)
	if err := RunMigrations(ctx, pool); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}
	return pool, NewStore(pool)
}

func TestMigrationsAreVersionedAndIdempotent(t *testing.T) {
	pool, _ := integrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := RunMigrations(ctx, pool); err != nil {
		t.Fatalf("second RunMigrations() error = %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM atlas_schema_migrations").Scan(&count); err != nil {
		t.Fatalf("count migration versions: %v", err)
	}
	if count != len(migrations) {
		t.Fatalf("applied migration count = %d, want %d", count, len(migrations))
	}
	var hasRequestID, hasOutcome bool
	if err := pool.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'atlas_audit_events' AND column_name = 'request_id'),
			EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'atlas_audit_events' AND column_name = 'outcome')`).Scan(&hasRequestID, &hasOutcome); err != nil {
		t.Fatalf("inspect audit metadata columns: %v", err)
	}
	if !hasRequestID || !hasOutcome {
		t.Fatalf("audit metadata columns present = request_id:%t outcome:%t, want both true", hasRequestID, hasOutcome)
	}
	var auditFilterIndexes int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes
		WHERE schemaname = current_schema() AND indexname IN (
			'atlas_audit_events_action_id_idx',
			'atlas_audit_events_resource_type_id_idx',
			'atlas_audit_events_actor_key_id_id_idx',
			'atlas_audit_events_outcome_id_idx'
		)`).Scan(&auditFilterIndexes); err != nil {
		t.Fatalf("inspect audit filter indexes: %v", err)
	}
	if auditFilterIndexes != 4 {
		t.Fatalf("audit filter index count = %d, want 4", auditFilterIndexes)
	}
	var hasPaginationIndex bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_indexes
		WHERE schemaname = current_schema() AND indexname = 'atlas_records_created_at_id_idx'
	)`).Scan(&hasPaginationIndex); err != nil {
		t.Fatalf("inspect records pagination index: %v", err)
	}
	if !hasPaginationIndex {
		t.Fatal("records pagination index is missing")
	}
	var hasUpdatedAt bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'atlas_records' AND column_name = 'updated_at'
	)`).Scan(&hasUpdatedAt); err != nil {
		t.Fatalf("inspect records updated_at column: %v", err)
	}
	if !hasUpdatedAt {
		t.Fatal("records updated_at column is missing")
	}
	var hasWebhookEndpoints, hasWebhookDeliveries bool
	if err := pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'atlas_webhook_endpoints'),
		EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'atlas_webhook_deliveries')`).Scan(&hasWebhookEndpoints, &hasWebhookDeliveries); err != nil {
		t.Fatalf("inspect webhook tables: %v", err)
	}
	if !hasWebhookEndpoints || !hasWebhookDeliveries {
		t.Fatalf("webhook tables present = endpoints:%t deliveries:%t, want both true", hasWebhookEndpoints, hasWebhookDeliveries)
	}
	var hasWebhookUpdatedAt bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'atlas_webhook_endpoints' AND column_name = 'updated_at'
	)`).Scan(&hasWebhookUpdatedAt); err != nil {
		t.Fatalf("inspect webhook updated_at column: %v", err)
	}
	if !hasWebhookUpdatedAt {
		t.Fatal("webhook endpoint updated_at column is missing")
	}
	var hasIdempotencyTable bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name = 'atlas_idempotency_keys'
	)`).Scan(&hasIdempotencyTable); err != nil {
		t.Fatalf("inspect idempotency table: %v", err)
	}
	if !hasIdempotencyTable {
		t.Fatal("idempotency table is missing")
	}
	var hasIdempotencyExpiryIndex, hasIdempotencyScopeIndex bool
	if err := pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'atlas_idempotency_keys_expires_at_idx'),
		EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'atlas_idempotency_keys_scope_unique')`).Scan(&hasIdempotencyExpiryIndex, &hasIdempotencyScopeIndex); err != nil {
		t.Fatalf("inspect idempotency indexes: %v", err)
	}
	if !hasIdempotencyExpiryIndex || !hasIdempotencyScopeIndex {
		t.Fatalf("idempotency indexes present = expiry:%t scope:%t, want both true", hasIdempotencyExpiryIndex, hasIdempotencyScopeIndex)
	}
	var retentionIndexes int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes
		WHERE schemaname = current_schema() AND indexname IN (
			'atlas_webhook_deliveries_retention_succeeded_idx',
			'atlas_webhook_deliveries_retention_failed_idx'
		)`).Scan(&retentionIndexes); err != nil {
		t.Fatalf("inspect webhook retention indexes: %v", err)
	}
	if retentionIndexes != 2 {
		t.Fatalf("webhook retention index count = %d, want 2", retentionIndexes)
	}
}

func TestRepositoryPersistsRetrievesAndEnforcesUniqueEmail(t *testing.T) {
	pool, store := integrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	email := fmt.Sprintf("phase2-%d-%d@example.test", time.Now().UnixNano(), testEmailCounter.Add(1))
	created, err := store.Create(ctx, "Atlas Integration", email)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	loaded, err := NewStore(pool).Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if loaded.ID != created.ID || loaded.Name != created.Name || loaded.Email != created.Email {
		t.Fatalf("Get() = %+v, want %+v", loaded, created)
	}
	if _, err := store.Create(ctx, "Duplicate", strings.ToUpper(email)); !errors.Is(err, records.ErrDuplicate) {
		t.Fatalf("duplicate Create() error = %v, want records.ErrDuplicate", err)
	}
}

func TestDatabaseAndMigrationFailuresAreReturned(t *testing.T) {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL integration test skipped")
	}
	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("create pool for failure test: %v", err)
	}
	pool.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := RunMigrations(ctx, pool); err == nil {
		t.Fatal("RunMigrations() on a closed pool succeeded, want a database error")
	}
	_, err = NewStore(pool).Create(ctx, "Atlas Failure", "failure@example.test")
	if !errors.Is(err, records.ErrUnavailable) {
		t.Fatalf("Create() error = %v, want records.ErrUnavailable", err)
	}
	_, err = NewStore(pool).Get(ctx, 1)
	if !errors.Is(err, records.ErrUnavailable) {
		t.Fatalf("Get() error = %v, want records.ErrUnavailable", err)
	}
	_, err = NewStore(pool).List(ctx, records.ListOptions{})
	if !errors.Is(err, records.ErrUnavailable) {
		t.Fatalf("List() error = %v, want records.ErrUnavailable", err)
	}
}

func TestOpenRejectsInvalidConnectionString(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := Open(ctx, "not a postgres URL"); err == nil {
		t.Fatal("Open() succeeded with malformed DATABASE_URL")
	}
}
