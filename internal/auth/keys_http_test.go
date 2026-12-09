package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newFilteredKeyHandler(t *testing.T) (http.Handler, *memoryKeyStore, map[string]int64) {
	t.Helper()
	store := newMemoryKeyStore()
	manager := NewKeyManager(store)
	ctx := context.Background()
	ids := make(map[string]int64)
	for _, role := range []Role{RoleAdmin, RoleReader, RoleWriter} {
		metadata, _, err := manager.Create(ctx, string(role), role, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids[string(role)] = metadata.ID
	}
	revoked, _, err := manager.Create(ctx, "revoked", RoleReader, nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := ids["admin"]
	if _, err := manager.Revoke(ctx, revoked.ID, &actor); err != nil {
		t.Fatal(err)
	}
	ids["revoked"] = revoked.ID
	expired, _, err := manager.Create(ctx, "expired", RoleWriter, nil)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Hour)
	store.mu.Lock()
	metadata := store.metadata[expired.ID]
	metadata.ExpiresAt = &past
	store.metadata[expired.ID] = metadata
	store.mu.Unlock()
	ids["expired"] = expired.ID
	return NewKeyHandler(manager), store, ids
}

func listKeyIDs(t *testing.T, handler http.Handler, query string) []int64 {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api-keys"+query, nil)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("GET /api-keys%s = %d %s", query, res.Code, res.Body)
	}
	var keys []KeyMetadata
	if err := json.Unmarshal(res.Body.Bytes(), &keys); err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, len(keys))
	for i := range keys {
		ids[i] = keys[i].ID
	}
	return ids
}

func TestKeyHandlerListFiltersAndPaginates(t *testing.T) {
	handler, _, ids := newFilteredKeyHandler(t)

	cases := []struct {
		name  string
		query string
		want  []int64
	}{
		{"all", "", []int64{ids["admin"], ids["reader"], ids["writer"], ids["revoked"], ids["expired"]}},
		{"role", "?role=admin", []int64{ids["admin"]}},
		{"active", "?status=active", []int64{ids["admin"], ids["reader"], ids["writer"]}},
		{"revoked", "?status=revoked", []int64{ids["revoked"]}},
		{"expired", "?status=expired", []int64{ids["expired"]}},
		{"all status", "?status=all", []int64{ids["admin"], ids["reader"], ids["writer"], ids["revoked"], ids["expired"]}},
		{"limit", "?limit=2", []int64{ids["admin"], ids["reader"]}},
		{"after id", fmt.Sprintf("?after_id=%d&limit=2", ids["reader"]), []int64{ids["writer"], ids["revoked"]}},
		{"role and status", "?role=writer&status=active", []int64{ids["writer"]}},
		{"filtered pagination", fmt.Sprintf("?status=active&after_id=%d&limit=1", ids["reader"]), []int64{ids["writer"]}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := listKeyIDs(t, handler, tc.query)
			if len(got) != len(tc.want) {
				t.Fatalf("ids = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("ids = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestKeyHandlerListRejectsInvalidQueries(t *testing.T) {
	handler, _, _ := newFilteredKeyHandler(t)
	cases := []struct {
		query string
		code  string
	}{
		{"?role=owner", "invalid_role"},
		{"?status=pending", "invalid_status"},
		{"?limit=0", "invalid_limit"},
		{"?limit=501", "invalid_limit"},
		{"?limit=abc", "invalid_limit"},
		{"?after_id=0", "invalid_after_id"},
		{"?after_id=01", "invalid_after_id"},
		{"?after_id=abc", "invalid_after_id"},
		{"?unknown=1", "invalid_query"},
		{"?limit=1&limit=2", "invalid_query"},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api-keys"+tc.query, nil)
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), tc.code) {
				t.Fatalf("GET /api-keys%s = %d %s, want 400 %s", tc.query, res.Code, res.Body, tc.code)
			}
		})
	}
}

func TestKeyManagerListRejectsInvalidFilter(t *testing.T) {
	store := newMemoryKeyStore()
	manager := NewKeyManager(store)
	badRole := Role("owner")
	if _, err := manager.List(context.Background(), KeyListFilter{Role: &badRole}); err != ErrInvalidRole {
		t.Fatalf("invalid role error = %v", err)
	}
	if _, err := manager.List(context.Background(), KeyListFilter{Status: "pending"}); err != ErrInvalidKeyStatus {
		t.Fatalf("invalid status error = %v", err)
	}
}
