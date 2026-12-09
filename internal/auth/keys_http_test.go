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

func patchKeyExpiry(t *testing.T, handler http.Handler, id int64, body string, principal *Principal) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api-keys/%d/expiry", id), strings.NewReader(body))
	if principal != nil {
		req = req.WithContext(ContextWithPrincipal(req.Context(), *principal))
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}

func TestKeyHandlerUpdatesAndClearsExpiry(t *testing.T) {
	handler, store, ids := newFilteredKeyHandler(t)
	admin := Principal{KeyID: ids["admin"], Role: RoleAdmin}
	future := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

	res := patchKeyExpiry(t, handler, ids["reader"], fmt.Sprintf(`{"expires_at":%q}`, future.Format(time.RFC3339)), &admin)
	if res.Code != http.StatusOK {
		t.Fatalf("set expiry = %d %s", res.Code, res.Body)
	}
	var updated KeyMetadata
	if err := json.Unmarshal(res.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.ExpiresAt == nil || !updated.ExpiresAt.Equal(future) {
		t.Fatalf("expiry = %v, want %v", updated.ExpiresAt, future)
	}
	store.mu.Lock()
	storedExpiry := store.metadata[ids["reader"]].ExpiresAt
	credentialExpiry := store.credentials[store.metadata[ids["reader"]].PublicID].ExpiresAt
	store.mu.Unlock()
	if storedExpiry == nil || !storedExpiry.Equal(future) {
		t.Fatalf("stored expiry = %v, want %v", storedExpiry, future)
	}
	if credentialExpiry == nil || !credentialExpiry.Equal(future) {
		t.Fatalf("credential expiry = %v, want %v", credentialExpiry, future)
	}

	res = patchKeyExpiry(t, handler, ids["reader"], `{"expires_at":null}`, &admin)
	if res.Code != http.StatusOK {
		t.Fatalf("clear expiry = %d %s", res.Code, res.Body)
	}
	if err := json.Unmarshal(res.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.ExpiresAt != nil {
		t.Fatalf("cleared expiry = %v, want nil", updated.ExpiresAt)
	}
	store.mu.Lock()
	storedExpiry = store.metadata[ids["reader"]].ExpiresAt
	credentialExpiry = store.credentials[store.metadata[ids["reader"]].PublicID].ExpiresAt
	store.mu.Unlock()
	if storedExpiry != nil || credentialExpiry != nil {
		t.Fatalf("cleared stored=%v credential=%v, want nil", storedExpiry, credentialExpiry)
	}
}

func TestKeyHandlerExpiryErrors(t *testing.T) {
	handler, _, ids := newFilteredKeyHandler(t)
	admin := Principal{KeyID: ids["admin"], Role: RoleAdmin}
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	cases := []struct {
		name      string
		id        int64
		body      string
		principal *Principal
		status    int
		code      string
	}{
		{"missing body", ids["reader"], ``, &admin, http.StatusBadRequest, "invalid_json"},
		{"missing field", ids["reader"], `{}`, &admin, http.StatusBadRequest, "invalid_json"},
		{"malformed timestamp", ids["reader"], `{"expires_at":"not-a-time"}`, &admin, http.StatusBadRequest, "invalid_json"},
		{"wrong type", ids["reader"], `{"expires_at":123}`, &admin, http.StatusBadRequest, "invalid_json"},
		{"unknown field", ids["reader"], `{"expires_at":null,"name":"x"}`, &admin, http.StatusBadRequest, "invalid_json"},
		{"past timestamp", ids["reader"], fmt.Sprintf(`{"expires_at":%q}`, past), &admin, http.StatusBadRequest, "invalid_expiry"},
		{"invalid id", 0, `{"expires_at":null}`, &admin, http.StatusBadRequest, "invalid_api_key_id"},
		{"missing key", 999999, `{"expires_at":null}`, &admin, http.StatusNotFound, "api_key_not_found"},
		{"revoked key", ids["revoked"], `{"expires_at":null}`, &admin, http.StatusConflict, "api_key_inactive"},
		{"expired key", ids["expired"], `{"expires_at":null}`, &admin, http.StatusConflict, "api_key_inactive"},
		{"unauthenticated", ids["reader"], `{"expires_at":null}`, nil, http.StatusUnauthorized, "authentication_required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := patchKeyExpiry(t, handler, tc.id, tc.body, tc.principal)
			if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.code) {
				t.Fatalf("status = %d body=%s, want %d %s", res.Code, res.Body, tc.status, tc.code)
			}
		})
	}

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api-keys/%d/expiry", ids["reader"]), nil)
	req = req.WithContext(ContextWithPrincipal(req.Context(), admin))
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != http.MethodPatch {
		t.Fatalf("GET expiry = %d Allow=%q, want 405 PATCH", res.Code, res.Header().Get("Allow"))
	}
}

func TestKeyManagerUpdateExpiryValidatesInput(t *testing.T) {
	store := newMemoryKeyStore()
	manager := NewKeyManager(store)
	ctx := context.Background()
	metadata, _, err := manager.Create(ctx, "expiring", RoleReader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.UpdateExpiry(ctx, 0, nil, nil); err != ErrKeyNotFound {
		t.Fatalf("invalid id error = %v", err)
	}
	past := time.Now().UTC().Add(-time.Minute)
	if _, err := manager.UpdateExpiry(ctx, metadata.ID, &past, nil); err != ErrInvalidExpiry {
		t.Fatalf("past expiry error = %v", err)
	}
	if _, err := manager.UpdateExpiry(ctx, 999999, nil, nil); err != ErrKeyNotFound {
		t.Fatalf("missing key error = %v", err)
	}
}
