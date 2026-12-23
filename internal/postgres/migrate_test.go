package postgres

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestLatestSchemaVersionMatchesMigrationList(t *testing.T) {
	if len(migrations) == 0 {
		t.Fatal("migrations list is empty")
	}
	last := migrations[len(migrations)-1].version
	if LatestSchemaVersion != last {
		t.Fatalf("LatestSchemaVersion = %d, want %d", LatestSchemaVersion, last)
	}
	compatibility := CurrentSchemaCompatibility()
	if compatibility.Minimum != MinCompatibleSchemaVersion {
		t.Fatalf("compatibility minimum = %d, want %d", compatibility.Minimum, MinCompatibleSchemaVersion)
	}
	if compatibility.Minimum != last {
		t.Fatalf("compatibility minimum = %d, want %d", compatibility.Minimum, last)
	}
	if compatibility.Maximum != MaxCompatibleSchemaVersion {
		t.Fatalf("compatibility maximum = %d, want %d", compatibility.Maximum, MaxCompatibleSchemaVersion)
	}
	if compatibility.Maximum < last {
		t.Fatalf("compatibility maximum = %d, want at least %d", compatibility.Maximum, last)
	}
	if compatibility.Minimum > compatibility.Maximum {
		t.Fatalf("compatibility range is inverted: %+v", compatibility)
	}
}

func TestCurrentSchemaCompatibilityReturnsIndependentValue(t *testing.T) {
	first := CurrentSchemaCompatibility()
	first.Minimum = 0
	first.Maximum = 100
	second := CurrentSchemaCompatibility()
	if second.Minimum != MinCompatibleSchemaVersion || second.Maximum != MaxCompatibleSchemaVersion {
		t.Fatalf("compatibility policy was mutated: got %+v, want %+v", second, SchemaCompatibility{
			Minimum: MinCompatibleSchemaVersion,
			Maximum: MaxCompatibleSchemaVersion,
		})
	}
}

func syntheticMigrations(through int64) []migration {
	result := make([]migration, 0, through)
	for version := int64(1); version <= through; version++ {
		result = append(result, migration{version: version})
	}
	return result
}

func syntheticSchemaState(through int64) SchemaState {
	versions := make([]int64, 0, through)
	for version := int64(1); version <= through; version++ {
		versions = append(versions, version)
	}
	return SchemaState{CurrentVersion: through, AppliedVersions: versions}
}

func TestApplicationSchemaValidationAllowsDeclaredFutureVersion(t *testing.T) {
	compatibility := SchemaCompatibility{Minimum: 17, Maximum: 18}
	migrationList := syntheticMigrations(17)

	for _, through := range []int64{17, 18} {
		t.Run(fmt.Sprintf("schema_%d", through), func(t *testing.T) {
			if err := validateApplicationSchemaHistoryForMigrations(
				syntheticSchemaState(through), compatibility, 17, migrationList,
			); err != nil {
				t.Fatalf("application validation for schema %d error = %v", through, err)
			}
		})
	}
}

func TestApplicationSchemaValidationRejectsUninitializedSchema(t *testing.T) {
	err := validateApplicationSchemaHistoryForMigrations(
		SchemaState{},
		SchemaCompatibility{Minimum: 17, Maximum: 18},
		17,
		syntheticMigrations(17),
	)
	if !errors.Is(err, ErrSchemaNotInitialized) {
		t.Fatalf("application validation error = %v, want ErrSchemaNotInitialized", err)
	}
}

func TestApplicationSchemaValidationRejectsNewerThanMaximum(t *testing.T) {
	err := validateApplicationSchemaHistoryForMigrations(
		syntheticSchemaState(19),
		SchemaCompatibility{Minimum: 17, Maximum: 18},
		17,
		syntheticMigrations(17),
	)
	if !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("application validation error = %v, want ErrSchemaTooNew", err)
	}
}

func TestApplicationSchemaValidationRejectsOlderThanMinimum(t *testing.T) {
	err := validateApplicationSchemaHistoryForMigrations(
		syntheticSchemaState(16),
		SchemaCompatibility{Minimum: 17, Maximum: 18},
		17,
		syntheticMigrations(17),
	)
	if !errors.Is(err, ErrSchemaTooOld) {
		t.Fatalf("application validation error = %v, want ErrSchemaTooOld", err)
	}
}

func TestApplicationSchemaValidationRejectsMissingVersion(t *testing.T) {
	state := syntheticSchemaState(18)
	state.AppliedVersions = append(state.AppliedVersions[:15], state.AppliedVersions[16:]...)
	err := validateApplicationSchemaHistoryForMigrations(
		state,
		SchemaCompatibility{Minimum: 17, Maximum: 18},
		17,
		syntheticMigrations(17),
	)
	if !errors.Is(err, ErrSchemaIncomplete) {
		t.Fatalf("application validation error = %v, want ErrSchemaIncomplete", err)
	}
}

func TestApplicationSchemaValidationRejectsUnknownKnownVersion(t *testing.T) {
	migrationList := []migration{{version: 1}, {version: 2}, {version: 4}}
	err := validateApplicationSchemaHistoryForMigrations(
		syntheticSchemaState(4),
		SchemaCompatibility{Minimum: 4, Maximum: 4},
		4,
		migrationList,
	)
	if !errors.Is(err, ErrSchemaUnknown) {
		t.Fatalf("application validation error = %v, want ErrSchemaUnknown", err)
	}
}

func TestApplicationSchemaValidationRejectsInvalidRanges(t *testing.T) {
	state := syntheticSchemaState(17)
	for _, compatibility := range []SchemaCompatibility{
		{Minimum: 0, Maximum: 17},
		{Minimum: 18, Maximum: 17},
		{Minimum: -1, Maximum: 17},
	} {
		if err := validateApplicationSchemaHistoryForMigrations(state, compatibility, 17, syntheticMigrations(17)); err == nil {
			t.Fatalf("application validation accepted invalid range %+v", compatibility)
		}
	}
}

func TestApplicationSchemaValidationRejectsDuplicateUnorderedOrInvalidVersions(t *testing.T) {
	tests := []struct {
		name      string
		state     SchemaState
		wantError error
	}{
		{
			name:      "duplicate",
			state:     SchemaState{CurrentVersion: 2, AppliedVersions: []int64{1, 1, 2}},
			wantError: ErrSchemaIncomplete,
		},
		{
			name:      "unordered",
			state:     SchemaState{CurrentVersion: 2, AppliedVersions: []int64{2, 1}},
			wantError: ErrSchemaIncomplete,
		},
		{
			name:      "zero",
			state:     SchemaState{CurrentVersion: 2, AppliedVersions: []int64{0, 1, 2}},
			wantError: ErrSchemaUnknown,
		},
		{
			name:      "current mismatch",
			state:     SchemaState{CurrentVersion: 3, AppliedVersions: []int64{1, 2}},
			wantError: ErrSchemaIncomplete,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateApplicationSchemaHistoryForMigrations(
				tt.state,
				SchemaCompatibility{Minimum: 1, Maximum: 3},
				3,
				syntheticMigrations(3),
			)
			if !errors.Is(err, tt.wantError) {
				t.Fatalf("application validation error = %v, want %v", err, tt.wantError)
			}
		})
	}
}

func TestStrictMigratorValidationRejectsSchemaNewerThanEmbeddedMigrations(t *testing.T) {
	err := validateMigrationHistoryForMigrations(
		syntheticSchemaState(18),
		17,
		syntheticMigrations(17),
	)
	if !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("migrator validation error = %v, want ErrSchemaTooNew", err)
	}
}

func TestStrictMigratorValidationAcceptsSchemaAtEmbeddedMaximum(t *testing.T) {
	if err := validateMigrationHistoryForMigrations(
		syntheticSchemaState(18),
		18,
		syntheticMigrations(18),
	); err != nil {
		t.Fatalf("migrator validation error = %v", err)
	}
}

func TestStrictMigratorValidationAcceptsOlderSchemaForUpgrade(t *testing.T) {
	if err := validateMigrationHistoryForMigrations(
		syntheticSchemaState(17),
		18,
		syntheticMigrations(18),
	); err != nil {
		t.Fatalf("migrator validation error = %v", err)
	}
}

func TestStrictMigratorValidationRejectsUnknownEmbeddedVersion(t *testing.T) {
	err := validateMigrationHistoryForMigrations(
		syntheticSchemaState(18),
		18,
		syntheticMigrations(17),
	)
	if !errors.Is(err, ErrSchemaUnknown) {
		t.Fatalf("migrator validation error = %v, want ErrSchemaUnknown", err)
	}
}

func TestLoadMigrationOptions(t *testing.T) {
	tests := []struct {
		name      string
		env       map[string]string
		wantLock  time.Duration
		wantStmt  time.Duration
		wantError bool
	}{
		{name: "defaults", wantLock: DefaultMigrationLockTimeout, wantStmt: DefaultMigrationStatementTimeout},
		{
			name:     "custom",
			env:      map[string]string{"ATLAS_MIGRATION_LOCK_TIMEOUT": "5s", "ATLAS_MIGRATION_STATEMENT_TIMEOUT": "2m"},
			wantLock: 5 * time.Second,
			wantStmt: 2 * time.Minute,
		},
		{name: "invalid lock", env: map[string]string{"ATLAS_MIGRATION_LOCK_TIMEOUT": "soon"}, wantError: true},
		{name: "too small lock", env: map[string]string{"ATLAS_MIGRATION_LOCK_TIMEOUT": "1ms"}, wantError: true},
		{name: "invalid statement", env: map[string]string{"ATLAS_MIGRATION_STATEMENT_TIMEOUT": "0s"}, wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			options, err := LoadMigrationOptions(func(key string) string { return tt.env[key] })
			if tt.wantError {
				if err == nil {
					t.Fatal("LoadMigrationOptions() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadMigrationOptions() error = %v", err)
			}
			if options.LockTimeout != tt.wantLock || options.StatementTimeout != tt.wantStmt {
				t.Fatalf("LoadMigrationOptions() = %+v, want lock=%s statement=%s", options, tt.wantLock, tt.wantStmt)
			}
		})
	}
}
