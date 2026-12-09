package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
)

func TestKeyExpiryUpdatePersistenceAndInactiveGuards(t *testing.T) {
	pool, _ := integrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewKeyStore(pool)
	manager := auth.NewKeyManager(store)
	unique := func(label string) string {
		return fmt.Sprintf("key-expiry-%s-%d", label, time.Now().UnixNano())
	}

	admin, _, err := manager.Create(ctx, unique("admin"), auth.RoleAdmin, nil)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	target, _, err := manager.CreateWithExpiry(ctx, unique("target"), auth.RoleReader, &first, &admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	later := first.Add(24 * time.Hour)
	updated, err := manager.UpdateExpiry(ctx, target.ID, &later, &admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ExpiresAt == nil || !updated.ExpiresAt.Equal(later) {
		t.Fatalf("updated expiry = %v, want %v", updated.ExpiresAt, later)
	}
	credential, err := store.LookupKey(ctx, target.PublicID)
	if err != nil {
		t.Fatal(err)
	}
	if credential.ExpiresAt == nil || !credential.ExpiresAt.Equal(later) {
		t.Fatalf("credential expiry = %v, want %v", credential.ExpiresAt, later)
	}

	cleared, err := manager.UpdateExpiry(ctx, target.ID, nil, &admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.ExpiresAt != nil {
		t.Fatalf("cleared expiry = %v, want nil", cleared.ExpiresAt)
	}
	credential, err = store.LookupKey(ctx, target.PublicID)
	if err != nil {
		t.Fatal(err)
	}
	if credential.ExpiresAt != nil {
		t.Fatalf("cleared credential expiry = %v, want nil", credential.ExpiresAt)
	}

	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_audit_events
		WHERE action = 'api_key.expiry_changed' AND resource_type = 'api_key' AND resource_id = $1`, target.ID).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 2 {
		t.Fatalf("expiry audit count = %d, want 2", auditCount)
	}

	past := time.Now().UTC().Add(-time.Minute)
	if _, err := manager.UpdateExpiry(ctx, target.ID, &past, &admin.ID); !errors.Is(err, auth.ErrInvalidExpiry) {
		t.Fatalf("past expiry error = %v", err)
	}
	if _, err := store.UpdateKeyExpiry(ctx, target.ID, &past, &admin.ID); !errors.Is(err, auth.ErrInvalidExpiry) {
		t.Fatalf("store past expiry error = %v", err)
	}
	if _, err := manager.UpdateExpiry(ctx, 999999, nil, &admin.ID); !errors.Is(err, auth.ErrKeyNotFound) {
		t.Fatalf("missing key error = %v", err)
	}

	revoked, _, err := manager.Create(ctx, unique("revoked"), auth.RoleReader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Revoke(ctx, revoked.ID, &admin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.UpdateExpiry(ctx, revoked.ID, &later, &admin.ID); !errors.Is(err, auth.ErrKeyInactive) {
		t.Fatalf("revoked key error = %v", err)
	}

	expired, _, err := manager.CreateWithExpiry(ctx, unique("expired"), auth.RoleReader, &first, &admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE atlas_api_keys SET expires_at = now() - interval '1 hour' WHERE id = $1`, expired.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.UpdateExpiry(ctx, expired.ID, &later, &admin.ID); !errors.Is(err, auth.ErrKeyInactive) {
		t.Fatalf("expired key error = %v", err)
	}
}
