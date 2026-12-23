package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

const (
	DefaultMigrationLockTimeout      = 30 * time.Second
	DefaultMigrationStatementTimeout = 10 * time.Minute

	// LatestSchemaVersion is the newest migration embedded in this binary.
	LatestSchemaVersion int64 = 17

	// MinCompatibleSchemaVersion and MaxCompatibleSchemaVersion are the
	// compile-time schema range this binary was built and tested against. They
	// are deliberately constants: no environment setting or mutable package
	// state can widen the range at runtime. The maximum may be newer than
	// LatestSchemaVersion, in which case the application may serve against the
	// newer schema but atlas migrate must still reject it because this binary
	// does not embed that migration's SQL.
	MinCompatibleSchemaVersion int64 = 17
	MaxCompatibleSchemaVersion int64 = 18
)

// CurrentSchemaCompatibility returns the immutable compile-time schema range.
// The maximum may name a schema newer than this binary's embedded migrations;
// application startup may accept it only after validating a contiguous
// migration history.
func CurrentSchemaCompatibility() SchemaCompatibility {
	return SchemaCompatibility{
		Minimum: MinCompatibleSchemaVersion,
		Maximum: MaxCompatibleSchemaVersion,
	}
}

var (
	ErrSchemaNotInitialized = errors.New("database schema is not initialized")
	ErrSchemaTooOld         = errors.New("database schema is older than this application supports")
	ErrSchemaTooNew         = errors.New("database schema is newer than this application supports")
	ErrSchemaIncomplete     = errors.New("database schema migration history is incomplete")
	ErrSchemaUnknown        = errors.New("database schema contains an unsupported migration version")
)

type migration struct {
	version int64
	up      string
}

var migrations = []migration{
	{version: 1, up: "migrations/000001_create_records.up.sql"},
	{version: 2, up: "migrations/000002_unique_normalized_email.up.sql"},
	{version: 3, up: "migrations/000003_create_roles.up.sql"},
	{version: 4, up: "migrations/000004_seed_roles.up.sql"},
	{version: 5, up: "migrations/000005_create_api_keys.up.sql"},
	{version: 6, up: "migrations/000006_index_api_keys.up.sql"},
	{version: 7, up: "migrations/000007_create_audit_events.up.sql"},
	{version: 8, up: "migrations/000008_add_api_key_expires_at.up.sql"},
	{version: 9, up: "migrations/000009_add_authentication_audit_metadata.up.sql"},
	{version: 10, up: "migrations/000010_index_records_for_pagination.up.sql"},
	{version: 11, up: "migrations/000011_create_webhooks.up.sql"},
	{version: 12, up: "migrations/000012_add_record_updated_at.up.sql"},
	{version: 13, up: "migrations/000013_index_audit_events_for_filtering.up.sql"},
	{version: 14, up: "migrations/000014_add_webhook_endpoint_updated_at.up.sql"},
	{version: 15, up: "migrations/000015_create_idempotency_keys.up.sql"},
	{version: 16, up: "migrations/000016_add_webhook_delivery_lease.up.sql"},
	{version: 17, up: "migrations/000017_add_webhook_delivery_retention_indexes.up.sql"},
}

type SchemaCompatibility struct {
	Minimum int64
	Maximum int64
}

type SchemaState struct {
	CurrentVersion  int64
	AppliedVersions []int64
}

type schemaQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type MigrationOptions struct {
	LockTimeout      time.Duration
	StatementTimeout time.Duration
}

type MigrationResult struct {
	FromVersion     int64
	ToVersion       int64
	AppliedVersions []int64
	Duration        time.Duration
}

func DefaultMigrationOptions() MigrationOptions {
	return MigrationOptions{
		LockTimeout:      DefaultMigrationLockTimeout,
		StatementTimeout: DefaultMigrationStatementTimeout,
	}
}

func LoadMigrationOptions(getenv func(string) string) (MigrationOptions, error) {
	options := DefaultMigrationOptions()
	var err error
	options.LockTimeout, err = durationSetting(getenv, "ATLAS_MIGRATION_LOCK_TIMEOUT", options.LockTimeout, time.Second, 5*time.Minute)
	if err != nil {
		return MigrationOptions{}, err
	}
	options.StatementTimeout, err = durationSetting(getenv, "ATLAS_MIGRATION_STATEMENT_TIMEOUT", options.StatementTimeout, time.Second, time.Hour)
	if err != nil {
		return MigrationOptions{}, err
	}
	return options, nil
}

func durationSetting(getenv func(string) string, name string, fallback, minimum, maximum time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value < minimum || value > maximum {
		return 0, fmt.Errorf("%s must be a duration between %s and %s", name, minimum, maximum)
	}
	return value, nil
}

func normalizeMigrationOptions(options MigrationOptions) (MigrationOptions, error) {
	defaults := DefaultMigrationOptions()
	if options.LockTimeout == 0 {
		options.LockTimeout = defaults.LockTimeout
	}
	if options.StatementTimeout == 0 {
		options.StatementTimeout = defaults.StatementTimeout
	}
	if options.LockTimeout < time.Millisecond || options.LockTimeout > time.Hour {
		return MigrationOptions{}, errors.New("migration lock timeout must be between 1ms and 1h")
	}
	if options.StatementTimeout < time.Millisecond || options.StatementTimeout > time.Hour {
		return MigrationOptions{}, errors.New("migration statement timeout must be between 1ms and 1h")
	}
	return options, nil
}

// Migrate applies all embedded forward migrations in one transaction. The
// caller is responsible for verifying the resulting schema compatibility.
func Migrate(ctx context.Context, pool *pgxpool.Pool, options MigrationOptions) (MigrationResult, error) {
	result := MigrationResult{AppliedVersions: make([]int64, 0)}
	if pool == nil {
		return result, errors.New("database pool is required")
	}
	options, err := normalizeMigrationOptions(options)
	if err != nil {
		return result, err
	}
	started := time.Now()
	if err := pool.Ping(ctx); err != nil {
		return result, fmt.Errorf("ping database before migrations: %w", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return result, fmt.Errorf("begin migration transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	if err := applyMigrationTimeouts(ctx, tx, options); err != nil {
		return result, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(731246801)`); err != nil {
		return result, fmt.Errorf("lock migrations: %w", err)
	}
	// Re-read the ledger under the advisory lock so concurrent migrators cannot
	// present a stale or partially applied history.
	state, err := inspectSchema(ctx, tx)
	switch {
	case err == nil:
		result.FromVersion = state.CurrentVersion
	case errors.Is(err, ErrSchemaNotInitialized):
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS atlas_schema_migrations (
			version bigint PRIMARY KEY,
			applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
			return result, fmt.Errorf("create migration tracking table: %w", err)
		}
		state = SchemaState{AppliedVersions: make([]int64, 0)}
	default:
		return result, err
	}
	if err := validateMigrationHistory(state); err != nil {
		return result, err
	}

	for _, migration := range migrations {
		var applied bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM atlas_schema_migrations WHERE version = $1)`,
			migration.version,
		).Scan(&applied); err != nil {
			return result, fmt.Errorf("read migration version %d: %w", migration.version, err)
		}
		if applied {
			continue
		}
		sql, err := fs.ReadFile(migrationFiles, migration.up)
		if err != nil {
			return result, fmt.Errorf("read migration version %d: %w", migration.version, err)
		}
		if _, err := tx.Exec(ctx, strings.TrimSpace(string(sql))); err != nil {
			return result, fmt.Errorf("apply migration version %d: %w", migration.version, err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO atlas_schema_migrations (version) VALUES ($1)`,
			migration.version,
		); err != nil {
			return result, fmt.Errorf("record migration version %d: %w", migration.version, err)
		}
		result.AppliedVersions = append(result.AppliedVersions, migration.version)
	}
	if err := tx.Commit(ctx); err != nil {
		return result, fmt.Errorf("commit migrations: %w", err)
	}

	postCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	state, err = InspectSchema(postCtx, pool)
	if err != nil {
		return result, fmt.Errorf("inspect schema after migrations: %w", err)
	}
	result.ToVersion = state.CurrentVersion
	result.Duration = time.Since(started)
	return result, nil
}

func applyMigrationTimeouts(ctx context.Context, tx pgx.Tx, options MigrationOptions) error {
	lockTimeout := strconv.FormatInt(options.LockTimeout.Milliseconds(), 10)
	if _, err := tx.Exec(ctx, `SELECT set_config('lock_timeout', $1, true)`, lockTimeout); err != nil {
		return fmt.Errorf("set migration lock timeout: %w", err)
	}
	statementTimeout := strconv.FormatInt(options.StatementTimeout.Milliseconds(), 10)
	if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`, statementTimeout); err != nil {
		return fmt.Errorf("set migration statement timeout: %w", err)
	}
	return nil
}

// RunMigrations preserves the existing helper contract for tests and callers
// that do not need custom timeout reporting.
func RunMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := Migrate(ctx, pool, DefaultMigrationOptions())
	return err
}

func InspectSchema(ctx context.Context, pool *pgxpool.Pool) (SchemaState, error) {
	return inspectSchema(ctx, pool)
}

func inspectSchema(ctx context.Context, queryer schemaQueryer) (SchemaState, error) {
	var exists bool
	if err := queryer.QueryRow(ctx, `SELECT to_regclass('atlas_schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return SchemaState{}, fmt.Errorf("inspect schema migration table: %w", err)
	}
	if !exists {
		return SchemaState{}, ErrSchemaNotInitialized
	}

	rows, err := queryer.Query(ctx, `SELECT version FROM atlas_schema_migrations ORDER BY version`)
	if err != nil {
		return SchemaState{}, fmt.Errorf("read schema migrations: %w", err)
	}
	defer rows.Close()

	applied := make([]int64, 0, len(migrations))
	for rows.Next() {
		var version int64
		if err := rows.Scan(&version); err != nil {
			return SchemaState{}, fmt.Errorf("scan schema migration: %w", err)
		}
		applied = append(applied, version)
	}
	if err := rows.Err(); err != nil {
		return SchemaState{}, fmt.Errorf("read schema migrations: %w", err)
	}
	if len(applied) == 0 {
		return SchemaState{}, ErrSchemaNotInitialized
	}
	return SchemaState{CurrentVersion: applied[len(applied)-1], AppliedVersions: applied}, nil
}

func validateSchemaCompatibility(compatibility SchemaCompatibility) error {
	if compatibility.Minimum <= 0 || compatibility.Maximum < compatibility.Minimum {
		return errors.New("schema compatibility range is invalid")
	}
	return nil
}

// validateContiguousHistory verifies that the ledger is exactly 1..N with no
// gaps, duplicates, invalid versions, or out-of-order entries. This check is
// shared by the application and migrator paths so both fail closed on an
// incomplete history.
func validateContiguousHistory(state SchemaState) error {
	if len(state.AppliedVersions) == 0 {
		return ErrSchemaNotInitialized
	}

	expected := int64(1)
	for _, version := range state.AppliedVersions {
		if version <= 0 {
			return fmt.Errorf("%w: version %d", ErrSchemaUnknown, version)
		}
		if version != expected {
			if version < expected {
				return fmt.Errorf("%w: duplicate or unordered migration version %d", ErrSchemaIncomplete, version)
			}
			return fmt.Errorf("%w: missing migration version %d", ErrSchemaIncomplete, expected)
		}
		expected++
	}
	if state.CurrentVersion != expected-1 {
		return fmt.Errorf("%w: current version %d does not match ledger tail %d", ErrSchemaIncomplete, state.CurrentVersion, expected-1)
	}
	return nil
}

// validateMigrationHistory is the strict migrator validator. It is used only
// by Migrate, where the binary must have embedded SQL for every version it is
// willing to apply. An application compatibility range must never be used to
// weaken this check.
func validateMigrationHistory(state SchemaState) error {
	return validateMigrationHistoryForMigrations(state, LatestSchemaVersion, migrations)
}

func validateMigrationHistoryForMigrations(state SchemaState, latest int64, migrationList []migration) error {
	if state.CurrentVersion > latest {
		return fmt.Errorf("%w: database version %d is above migration version %d", ErrSchemaTooNew, state.CurrentVersion, latest)
	}
	// A fresh migrator starts with an empty ledger and must be allowed to
	// create it. Application validation still rejects an uninitialized schema.
	if len(state.AppliedVersions) == 0 {
		if state.CurrentVersion != 0 {
			return fmt.Errorf("%w: current version %d has no ledger entries", ErrSchemaIncomplete, state.CurrentVersion)
		}
		return nil
	}
	if err := validateContiguousHistory(state); err != nil {
		return err
	}

	known := make(map[int64]struct{}, len(migrationList))
	for _, migration := range migrationList {
		known[migration.version] = struct{}{}
	}
	applied := make(map[int64]struct{}, len(state.AppliedVersions))
	for _, version := range state.AppliedVersions {
		if _, ok := known[version]; !ok {
			return fmt.Errorf("%w: version %d", ErrSchemaUnknown, version)
		}
		applied[version] = struct{}{}
	}
	for _, migration := range migrationList {
		if migration.version > state.CurrentVersion {
			continue
		}
		if _, ok := applied[migration.version]; !ok {
			return fmt.Errorf("%w: missing migration version %d", ErrSchemaIncomplete, migration.version)
		}
	}
	return nil
}

// validateApplicationSchemaHistory is the application-facing validator. It
// accepts a schema newer than this binary's embedded migrations only when the
// compile-time compatibility maximum explicitly permits it. It never executes
// SQL and does not permit the migrator to bypass its embedded-migration check.
func validateApplicationSchemaHistory(state SchemaState, compatibility SchemaCompatibility) error {
	return validateApplicationSchemaHistoryForMigrations(state, compatibility, LatestSchemaVersion, migrations)
}

func validateApplicationSchemaHistoryForMigrations(state SchemaState, compatibility SchemaCompatibility, latest int64, migrationList []migration) error {
	if err := validateSchemaCompatibility(compatibility); err != nil {
		return err
	}
	if len(state.AppliedVersions) == 0 {
		return ErrSchemaNotInitialized
	}
	if state.CurrentVersion < compatibility.Minimum {
		return fmt.Errorf("%w: database version %d is below minimum %d", ErrSchemaTooOld, state.CurrentVersion, compatibility.Minimum)
	}
	if state.CurrentVersion > compatibility.Maximum {
		return fmt.Errorf("%w: database version %d is above maximum %d", ErrSchemaTooNew, state.CurrentVersion, compatibility.Maximum)
	}
	if err := validateContiguousHistory(state); err != nil {
		return err
	}

	known := make(map[int64]struct{}, len(migrationList))
	for _, migration := range migrationList {
		known[migration.version] = struct{}{}
	}
	applied := make(map[int64]struct{}, len(state.AppliedVersions))
	for _, version := range state.AppliedVersions {
		if version <= latest {
			if _, ok := known[version]; !ok {
				return fmt.Errorf("%w: version %d", ErrSchemaUnknown, version)
			}
		}
		applied[version] = struct{}{}
	}
	for _, migration := range migrationList {
		if migration.version > state.CurrentVersion {
			continue
		}
		if _, ok := applied[migration.version]; !ok {
			return fmt.Errorf("%w: missing migration version %d", ErrSchemaIncomplete, migration.version)
		}
	}
	return nil
}

func VerifySchema(ctx context.Context, pool *pgxpool.Pool) error {
	return VerifySchemaCompatibility(ctx, pool, CurrentSchemaCompatibility())
}

// VerifySchemaCompatibility validates an explicit compatibility range for
// tests and callers that need to inspect a proposed policy. Production
// application startup uses VerifySchema, which always reads the immutable
// compile-time policy.
func VerifySchemaCompatibility(ctx context.Context, pool *pgxpool.Pool, compatibility SchemaCompatibility) error {
	if err := validateSchemaCompatibility(compatibility); err != nil {
		return err
	}
	state, err := InspectSchema(ctx, pool)
	if err != nil {
		return err
	}
	return validateApplicationSchemaHistory(state, compatibility)
}

func IsSchemaCompatibilityError(err error) bool {
	return errors.Is(err, ErrSchemaNotInitialized) ||
		errors.Is(err, ErrSchemaTooOld) ||
		errors.Is(err, ErrSchemaTooNew) ||
		errors.Is(err, ErrSchemaIncomplete) ||
		errors.Is(err, ErrSchemaUnknown)
}
