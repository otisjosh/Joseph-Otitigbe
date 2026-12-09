package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
)

func keyListIDs(keys []auth.KeyMetadata) []int64 {
	ids := make([]int64, len(keys))
	for i := range keys {
		ids[i] = keys[i].ID
	}
	return ids
}

func assertKeyListIDs(t *testing.T, got []auth.KeyMetadata, want ...int64) {
	t.Helper()
	ids := keyListIDs(got)
	if len(ids) != len(want) {
		t.Fatalf("key ids = %v, want %v", ids, want)
	}
	for i := range ids {
		if ids[i] != want[i] {
			t.Fatalf("key ids = %v, want %v", ids, want)
		}
	}
}

func TestKeyListFiltersAndCursorPagination(t *testing.T) {
	pool, _ := integrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewKeyStore(pool)
	manager := auth.NewKeyManager(store)
	unique := func(label string) string {
		return fmt.Sprintf("key-filter-%s-%d", label, time.Now().UnixNano())
	}

	marker, _, err := manager.Create(ctx, unique("marker"), auth.RoleReader, nil)
	if err != nil {
		t.Fatal(err)
	}
	admin, _, err := manager.Create(ctx, unique("admin"), auth.RoleAdmin, nil)
	if err != nil {
		t.Fatal(err)
	}
	reader, _, err := manager.Create(ctx, unique("reader"), auth.RoleReader, nil)
	if err != nil {
		t.Fatal(err)
	}
	writer, _, err := manager.Create(ctx, unique("writer"), auth.RoleWriter, nil)
	if err != nil {
		t.Fatal(err)
	}
	revoked, _, err := manager.Create(ctx, unique("revoked"), auth.RoleReader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Revoke(ctx, revoked.ID, &admin.ID); err != nil {
		t.Fatal(err)
	}
	expired, _, err := manager.Create(ctx, unique("expired"), auth.RoleWriter, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE atlas_api_keys SET expires_at = now() - interval '1 hour' WHERE id = $1`, expired.ID); err != nil {
		t.Fatal(err)
	}

	adminRole := auth.RoleAdmin
	writerRole := auth.RoleWriter
	cases := []struct {
		name   string
		filter auth.KeyListFilter
		want   []int64
	}{
		{"all", auth.KeyListFilter{AfterID: marker.ID}, []int64{admin.ID, reader.ID, writer.ID, revoked.ID, expired.ID}},
		{"role", auth.KeyListFilter{Role: &adminRole, AfterID: marker.ID}, []int64{admin.ID}},
		{"active", auth.KeyListFilter{Status: auth.KeyStatusActive, AfterID: marker.ID}, []int64{admin.ID, reader.ID, writer.ID}},
		{"revoked", auth.KeyListFilter{Status: auth.KeyStatusRevoked, AfterID: marker.ID}, []int64{revoked.ID}},
		{"expired", auth.KeyListFilter{Status: auth.KeyStatusExpired, AfterID: marker.ID}, []int64{expired.ID}},
		{"limit", auth.KeyListFilter{AfterID: marker.ID, Limit: 2}, []int64{admin.ID, reader.ID}},
		{"cursor", auth.KeyListFilter{AfterID: reader.ID, Limit: 1}, []int64{writer.ID}},
		{"role and status", auth.KeyListFilter{Role: &writerRole, Status: auth.KeyStatusActive, AfterID: marker.ID}, []int64{writer.ID}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			keys, err := manager.List(ctx, tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			assertKeyListIDs(t, keys, tc.want...)
		})
	}

	invalidRole := auth.Role("owner")
	if _, err := manager.List(ctx, auth.KeyListFilter{Role: &invalidRole}); !errors.Is(err, auth.ErrInvalidRole) {
		t.Fatalf("invalid role error = %v", err)
	}
	if _, err := manager.List(ctx, auth.KeyListFilter{Status: "pending"}); !errors.Is(err, auth.ErrInvalidKeyStatus) {
		t.Fatalf("invalid status error = %v", err)
	}
}
