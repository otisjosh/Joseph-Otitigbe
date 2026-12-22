package postgres

import (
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
	if CurrentSchemaCompatibility.Minimum != last || CurrentSchemaCompatibility.Maximum != last {
		t.Fatalf("CurrentSchemaCompatibility = %+v, want exact version %d", CurrentSchemaCompatibility, last)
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
