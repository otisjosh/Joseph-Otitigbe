package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
)

func TestCreateValidatesAndDetectsDuplicates(t *testing.T) {
	store := NewStore()
	record, err := store.Create(context.Background(), " Ada Lovelace ", " ada@example.com ")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if record.ID != 1 || record.Name != "Ada Lovelace" || record.Email != "ada@example.com" {
		t.Fatalf("unexpected record: %+v", record)
	}
	if _, err := store.Create(context.Background(), "Another Name", "ADA@example.com"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate error = %v, want ErrDuplicate", err)
	}
	if _, err := store.Create(context.Background(), " ", "bad"); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("invalid input error = %v, want ErrInvalidRecord", err)
	}
}

func TestStoreBulkCreateIsAtomic(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	created, err := store.BulkCreate(ctx, []RecordInput{
		{Name: " Ada Lovelace ", Email: " ada@example.com "},
		{Name: "Grace Hopper", Email: "grace@example.com"},
	})
	if err != nil {
		t.Fatalf("BulkCreate() error = %v", err)
	}
	if len(created) != 2 || created[0].ID != 1 || created[0].Name != "Ada Lovelace" || created[0].Email != "ada@example.com" || created[1].ID != 2 {
		t.Fatalf("BulkCreate() = %+v, want two normalized records", created)
	}
	if _, err := store.BulkCreate(ctx, []RecordInput{
		{Name: "Alan Turing", Email: "alan@example.com"},
		{Name: "Duplicate", Email: "ADA@example.com"},
	}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate batch error = %v, want ErrDuplicate", err)
	}
	if _, err := store.Get(ctx, 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get() after failed batch error = %v, want ErrNotFound", err)
	}
	if _, err := store.BulkCreate(ctx, []RecordInput{{Name: "Existing", Email: "ada@example.com"}}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("existing duplicate error = %v, want ErrDuplicate", err)
	}
	if _, err := store.BulkCreate(ctx, []RecordInput{{Name: "Bad", Email: "not-an-email"}}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("invalid batch error = %v, want ErrInvalidRecord", err)
	}
	if _, err := store.BulkCreate(ctx, nil); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("empty batch error = %v, want ErrInvalidRecord", err)
	}
	tooMany := make([]RecordInput, MaxBulkRecords+1)
	for i := range tooMany {
		tooMany[i] = RecordInput{Name: "Valid", Email: fmt.Sprintf("valid-%d@example.com", i)}
	}
	if _, err := store.BulkCreate(ctx, tooMany); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("oversized batch error = %v, want ErrInvalidRecord", err)
	}
}

func TestStoreHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	store := NewStore()
	if _, err := store.Create(ctx, "Ada", "ada@example.com"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Create() error = %v, want context.Canceled", err)
	}
	if _, err := store.BulkCreate(ctx, []RecordInput{{Name: "Ada", Email: "ada@example.com"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("BulkCreate() error = %v, want context.Canceled", err)
	}
	if _, err := store.Get(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get() error = %v, want context.Canceled", err)
	}
	if _, err := store.List(ctx, ListOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("List() error = %v, want context.Canceled", err)
	}
	name := "Ada"
	if _, err := store.Update(ctx, 1, UpdateInput{Name: &name}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Update() error = %v, want context.Canceled", err)
	}
	if _, err := store.Delete(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete() error = %v, want context.Canceled", err)
	}
}

func TestEmailValidation(t *testing.T) {
	tests := []struct {
		email string
		valid bool
	}{
		{"ada@example.com", true},
		{"ada+tag@sub.example.co", true},
		{"ada@example", false},
		{"ada@.example.com", false},
		{"ada@example..com", false},
		{"ada@-example.com", false},
		{"ada@example-.com", false},
		{"ada@@example.com", false},
		{"Ada <ada@example.com>", false},
		{"ada example@example.com", false},
		{"ada@example.com.", false},
		{strings.Repeat("a", 243) + "@example.com", false},
	}
	for _, test := range tests {
		t.Run(test.email, func(t *testing.T) {
			if got := validEmail(test.email); got != test.valid {
				t.Errorf("validEmail(%q) = %v, want %v", test.email, got, test.valid)
			}
		})
	}
}

func performRequest(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}

func performIdempotentRequest(handler http.Handler, method, path, body, key string, actorID int64) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(auth.ContextWithPrincipal(req.Context(), auth.Principal{KeyID: actorID, Role: auth.RoleWriter}))
	req.Header.Set(IdempotencyHeader, key)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}

func TestHandlerCreateDuplicateAndGet(t *testing.T) {
	handler := NewHandler(NewStore())
	first := performRequest(handler, http.MethodPost, "/records", `{"name":"Ada","email":"ada@example.com"}`)
	if first.Code != http.StatusCreated {
		t.Fatalf("first create status = %d, want %d: %s", first.Code, http.StatusCreated, first.Body)
	}
	duplicate := performRequest(handler, http.MethodPost, "/records", `{"name":"Ada","email":"ADA@example.com"}`)
	if duplicate.Code != http.StatusConflict {
		t.Fatalf("duplicate status = %d, want %d", duplicate.Code, http.StatusConflict)
	}
	get := performRequest(handler, http.MethodGet, "/records/1", "")
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), "ada@example.com") {
		t.Fatalf("GET response = %d %q", get.Code, get.Body.String())
	}
}

func TestHandlerBulkCreatesRecords(t *testing.T) {
	handler := NewHandler(NewStore())
	res := performRequest(handler, http.MethodPost, "/records/bulk", `{"records":[{"name":" Ada ","email":" ada@example.com "},{"name":"Grace","email":"grace@example.com"}]}`)
	if res.Code != http.StatusCreated {
		t.Fatalf("POST /records/bulk = %d %q, want 201", res.Code, res.Body.String())
	}
	var created struct {
		Records []Record `json:"records"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil || len(created.Records) != 2 || created.Records[0].ID != 1 || created.Records[0].Name != "Ada" || created.Records[1].ID != 2 {
		t.Fatalf("bulk create response = %+v, error = %v", created, err)
	}

	duplicate := performRequest(handler, http.MethodPost, "/records/bulk", `{"records":[{"name":"Alan","email":"alan@example.com"},{"name":"Duplicate","email":"ADA@example.com"}]}`)
	if duplicate.Code != http.StatusConflict || !strings.Contains(duplicate.Body.String(), "duplicate_record") {
		t.Fatalf("duplicate bulk response = %d %q, want 409 duplicate_record", duplicate.Code, duplicate.Body.String())
	}
	if res := performRequest(handler, http.MethodGet, "/records/3", ""); res.Code != http.StatusNotFound {
		t.Fatalf("record 3 after failed batch = %d, want 404", res.Code)
	}

	for _, test := range []struct {
		body string
		code string
	}{
		{`{"records":[]}`, "invalid_record"},
		{`{"records":[{"name":"Bad","email":"not-an-email"}]}`, "invalid_record"},
		{`{"records":[{"name":"No Email"}]}`, "invalid_record"},
		{`{"records":[{"name":"Ada","email":"ada@example.com"}],"extra":true}`, "invalid_json"},
		{`{"records":[{"name":"Ada","email":"ada@example.com"}]} trailing`, "invalid_json"},
	} {
		res := performRequest(handler, http.MethodPost, "/records/bulk", test.body)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), test.code) {
			t.Errorf("bulk body %q = %d %q, want 400 %s", test.body, res.Code, res.Body.String(), test.code)
		}
	}

	var tooMany strings.Builder
	tooMany.WriteString(`{"records":[`)
	for i := 0; i <= MaxBulkRecords; i++ {
		if i > 0 {
			tooMany.WriteString(",")
		}
		fmt.Fprintf(&tooMany, `{"name":"Person %d","email":"person-%d@example.com"}`, i, i)
	}
	tooMany.WriteString("]}")
	if res := performRequest(handler, http.MethodPost, "/records/bulk", tooMany.String()); res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_record") {
		t.Fatalf("oversized bulk batch = %d %q, want 400 invalid_record", res.Code, res.Body.String())
	}

	oversized := performRequest(handler, http.MethodPost, "/records/bulk", `{"records":[{"name":"`+strings.Repeat("a", maxRequestBody)+`","email":"ada@example.com"}]}`)
	if oversized.Code != http.StatusRequestEntityTooLarge || !strings.Contains(oversized.Body.String(), "request_too_large") {
		t.Fatalf("oversized bulk request = %d %q, want 413 request_too_large", oversized.Code, oversized.Body.String())
	}

	method := performRequest(handler, http.MethodGet, "/records/bulk", "")
	if method.Code != http.StatusMethodNotAllowed || method.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET /records/bulk = %d Allow=%q, want 405 Allow POST", method.Code, method.Header().Get("Allow"))
	}
}

func TestValidateUpdate(t *testing.T) {
	if _, err := ValidateUpdate(UpdateInput{}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("empty update error = %v, want ErrInvalidRecord", err)
	}
	blank := "  "
	if _, err := ValidateUpdate(UpdateInput{Name: &blank}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("blank name error = %v, want ErrInvalidRecord", err)
	}
	badEmail := "not-an-email"
	if _, err := ValidateUpdate(UpdateInput{Email: &badEmail}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("bad email error = %v, want ErrInvalidRecord", err)
	}
	name := "  Ada Byron  "
	email := "  ada.byron@example.com  "
	got, err := ValidateUpdate(UpdateInput{Name: &name, Email: &email})
	if err != nil {
		t.Fatalf("ValidateUpdate() error = %v", err)
	}
	if got.Name == nil || *got.Name != "Ada Byron" || got.Email == nil || *got.Email != "ada.byron@example.com" {
		t.Fatalf("ValidateUpdate() = %+v, want trimmed fields", got)
	}
}

func TestStoreUpdateAndDelete(t *testing.T) {
	store := NewStore()
	clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time {
		current := clock
		clock = clock.Add(time.Minute)
		return current
	}
	ctx := context.Background()
	ada, err := store.Create(ctx, "Ada Lovelace", "ada@example.com")
	if err != nil {
		t.Fatalf("Create(ada) error = %v", err)
	}
	grace, err := store.Create(ctx, "Grace Hopper", "grace@example.com")
	if err != nil {
		t.Fatalf("Create(grace) error = %v", err)
	}

	name := "Ada Byron"
	updated, err := store.Update(ctx, ada.ID, UpdateInput{Name: &name})
	if err != nil {
		t.Fatalf("Update(name) error = %v", err)
	}
	if updated.Name != name || updated.Email != ada.Email || !updated.UpdatedAt.After(ada.UpdatedAt) {
		t.Fatalf("updated record = %+v, want new name, unchanged email, and later updated_at", updated)
	}

	duplicate := grace.Email
	if _, err := store.Update(ctx, ada.ID, UpdateInput{Email: &duplicate}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate email error = %v, want ErrDuplicate", err)
	}

	email := "ada.byron@example.com"
	updated, err = store.Update(ctx, ada.ID, UpdateInput{Email: &email})
	if err != nil || updated.Email != email || updated.Name != name {
		t.Fatalf("Update(email) = %+v, error = %v, want new email and preserved name", updated, err)
	}
	if _, err := store.Update(ctx, 999, UpdateInput{Name: &name}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing update error = %v, want ErrNotFound", err)
	}

	deleted, err := store.Delete(ctx, ada.ID)
	if err != nil || deleted.ID != ada.ID || deleted.Email != email {
		t.Fatalf("Delete() = %+v, error = %v, want deleted record", deleted, err)
	}
	if _, err := store.Get(ctx, ada.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get() after delete error = %v, want ErrNotFound", err)
	}
	if _, err := store.Delete(ctx, ada.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Delete() error = %v, want ErrNotFound", err)
	}
	if _, err := store.Create(ctx, "Ada Again", email); err != nil {
		t.Fatalf("Create() with deleted email error = %v, want success", err)
	}
}

func TestHandlerUpdateAndDelete(t *testing.T) {
	handler := NewHandler(NewStore())
	if res := performRequest(handler, http.MethodPost, "/records", `{"name":"Ada","email":"ada@example.com"}`); res.Code != http.StatusCreated {
		t.Fatalf("first create status = %d, want %d", res.Code, http.StatusCreated)
	}
	if res := performRequest(handler, http.MethodPost, "/records", `{"name":"Grace","email":"grace@example.com"}`); res.Code != http.StatusCreated {
		t.Fatalf("second create status = %d, want %d", res.Code, http.StatusCreated)
	}

	patch := performRequest(handler, http.MethodPatch, "/records/1", `{"name":"Ada Byron"}`)
	if patch.Code != http.StatusOK || !strings.Contains(patch.Body.String(), "Ada Byron") || !strings.Contains(patch.Body.String(), "updated_at") {
		t.Fatalf("PATCH response = %d %q", patch.Code, patch.Body.String())
	}
	duplicate := performRequest(handler, http.MethodPatch, "/records/1", `{"email":"grace@example.com"}`)
	if duplicate.Code != http.StatusConflict || !strings.Contains(duplicate.Body.String(), "duplicate_record") {
		t.Fatalf("duplicate PATCH response = %d %q", duplicate.Code, duplicate.Body.String())
	}

	for _, test := range []struct {
		body   string
		status int
		code   string
	}{
		{`{}`, http.StatusBadRequest, "invalid_record"},
		{`{"name":" "}`, http.StatusBadRequest, "invalid_record"},
		{`{"email":"bad"}`, http.StatusBadRequest, "invalid_record"},
		{`{"extra":1}`, http.StatusBadRequest, "invalid_json"},
		{`{`, http.StatusBadRequest, "invalid_json"},
		{`{"name":"Ada"} trailing`, http.StatusBadRequest, "invalid_json"},
	} {
		res := performRequest(handler, http.MethodPatch, "/records/1", test.body)
		if res.Code != test.status || !strings.Contains(res.Body.String(), test.code) {
			t.Errorf("PATCH body %q = %d %q, want %d %s", test.body, res.Code, res.Body.String(), test.status, test.code)
		}
	}

	oversized := performRequest(handler, http.MethodPatch, "/records/1", `{"name":"`+strings.Repeat("a", maxRequestBody)+`"}`)
	if oversized.Code != http.StatusRequestEntityTooLarge || !strings.Contains(oversized.Body.String(), "request_too_large") {
		t.Fatalf("oversized PATCH response = %d %q, want 413 request_too_large", oversized.Code, oversized.Body.String())
	}
	if res := performRequest(handler, http.MethodPatch, "/records/999", `{"name":"Nobody"}`); res.Code != http.StatusNotFound {
		t.Fatalf("missing PATCH status = %d, want %d", res.Code, http.StatusNotFound)
	}

	deleteRes := performRequest(handler, http.MethodDelete, "/records/1", "")
	if deleteRes.Code != http.StatusNoContent || deleteRes.Body.Len() != 0 {
		t.Fatalf("DELETE response = %d %q, want empty 204", deleteRes.Code, deleteRes.Body.String())
	}
	if res := performRequest(handler, http.MethodGet, "/records/1", ""); res.Code != http.StatusNotFound {
		t.Fatalf("GET after DELETE status = %d, want %d", res.Code, http.StatusNotFound)
	}
	if res := performRequest(handler, http.MethodDelete, "/records/1", ""); res.Code != http.StatusNotFound {
		t.Fatalf("second DELETE status = %d, want %d", res.Code, http.StatusNotFound)
	}
	if res := performRequest(handler, http.MethodDelete, "/records/999", ""); res.Code != http.StatusNotFound {
		t.Fatalf("missing DELETE status = %d, want %d", res.Code, http.StatusNotFound)
	}
}

func TestHandlerIdempotentSingleRecordCreation(t *testing.T) {
	store := NewStore()
	handler := NewHandler(store)
	body := `{"name":"Ada Lovelace","email":"ada@example.com"}`

	first := performIdempotentRequest(handler, http.MethodPost, "/records", body, "single-key", 7)
	if first.Code != http.StatusCreated {
		t.Fatalf("first idempotent create = %d %q, want 201", first.Code, first.Body.String())
	}
	second := performIdempotentRequest(handler, http.MethodPost, "/records", body, "single-key", 7)
	if second.Code != http.StatusCreated || second.Body.String() != first.Body.String() {
		t.Fatalf("replayed create = %d %q, want 201 %q", second.Code, second.Body.String(), first.Body.String())
	}
	if len(store.records) != 1 {
		t.Fatalf("records after replay = %d, want 1", len(store.records))
	}

	different := performIdempotentRequest(handler, http.MethodPost, "/records", `{"name":"Grace Hopper","email":"grace@example.com"}`, "single-key", 7)
	if different.Code != http.StatusConflict || !strings.Contains(different.Body.String(), "idempotency_key_reused") {
		t.Fatalf("different payload = %d %q, want 409 idempotency_key_reused", different.Code, different.Body.String())
	}
	if len(store.records) != 1 {
		t.Fatalf("records after conflict = %d, want 1", len(store.records))
	}
}

func TestHandlerIdempotentBulkCreation(t *testing.T) {
	store := NewStore()
	handler := NewHandler(store)
	body := `{"records":[{"name":"Ada Lovelace","email":"ada@example.com"},{"name":"Grace Hopper","email":"grace@example.com"}]}`

	first := performIdempotentRequest(handler, http.MethodPost, "/records/bulk", body, "bulk-key", 7)
	if first.Code != http.StatusCreated {
		t.Fatalf("first idempotent bulk create = %d %q, want 201", first.Code, first.Body.String())
	}
	second := performIdempotentRequest(handler, http.MethodPost, "/records/bulk", body, "bulk-key", 7)
	if second.Code != http.StatusCreated || second.Body.String() != first.Body.String() {
		t.Fatalf("replayed bulk create = %d %q, want 201 %q", second.Code, second.Body.String(), first.Body.String())
	}
	if len(store.records) != 2 {
		t.Fatalf("records after bulk replay = %d, want 2", len(store.records))
	}

	different := performIdempotentRequest(handler, http.MethodPost, "/records/bulk", `{"records":[{"name":"Alan Turing","email":"alan@example.com"}]}`, "bulk-key", 7)
	if different.Code != http.StatusConflict || !strings.Contains(different.Body.String(), "idempotency_key_reused") {
		t.Fatalf("different bulk payload = %d %q, want 409 idempotency_key_reused", different.Code, different.Body.String())
	}
	if len(store.records) != 2 {
		t.Fatalf("records after bulk conflict = %d, want 2", len(store.records))
	}
}

func TestHandlerIdempotencyScopeIsPerActorAndEndpoint(t *testing.T) {
	store := NewStore()
	handler := NewHandler(store)
	key := "shared-key"

	if res := performIdempotentRequest(handler, http.MethodPost, "/records", `{"name":"Ada","email":"ada@example.com"}`, key, 7); res.Code != http.StatusCreated {
		t.Fatalf("single create = %d %q, want 201", res.Code, res.Body.String())
	}
	if res := performIdempotentRequest(handler, http.MethodPost, "/records/bulk", `{"records":[{"name":"Grace","email":"grace@example.com"}]}`, key, 7); res.Code != http.StatusCreated {
		t.Fatalf("bulk create with same key = %d %q, want 201", res.Code, res.Body.String())
	}
	if res := performIdempotentRequest(handler, http.MethodPost, "/records", `{"name":"Katherine","email":"katherine@example.com"}`, key, 8); res.Code != http.StatusCreated {
		t.Fatalf("other actor create with same key = %d %q, want 201", res.Code, res.Body.String())
	}
	if len(store.records) != 3 {
		t.Fatalf("records after scoped creates = %d, want 3", len(store.records))
	}
}

func TestHandlerValidatesIdempotencyKey(t *testing.T) {
	handler := NewHandler(NewStore())
	for _, test := range []struct {
		name string
		key  string
	}{
		{"empty", ""},
		{"too long", strings.Repeat("a", MaxIdempotencyKeyLength+1)},
		{"space", "bad key"},
		{"control", "bad\tkey"},
	} {
		t.Run(test.name, func(t *testing.T) {
			res := performIdempotentRequest(handler, http.MethodPost, "/records", `{"name":"Ada","email":"ada@example.com"}`, test.key, 7)
			if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_idempotency_key") {
				t.Fatalf("key %q = %d %q, want 400 invalid_idempotency_key", test.key, res.Code, res.Body.String())
			}
		})
	}

	valid := performIdempotentRequest(handler, http.MethodPost, "/records", `{"name":"Max Key","email":"max-key@example.com"}`, strings.Repeat("a", MaxIdempotencyKeyLength), 7)
	if valid.Code != http.StatusCreated {
		t.Fatalf("maximum-length key = %d %q, want 201", valid.Code, valid.Body.String())
	}

	req := httptest.NewRequest(http.MethodPost, "/records", strings.NewReader(`{"name":"Ada","email":"ada@example.com"}`))
	req = req.WithContext(auth.ContextWithPrincipal(req.Context(), auth.Principal{KeyID: 7, Role: auth.RoleWriter}))
	req.Header.Add(IdempotencyHeader, "first")
	req.Header.Add(IdempotencyHeader, "second")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_idempotency_key") {
		t.Fatalf("duplicate headers = %d %q, want 400 invalid_idempotency_key", res.Code, res.Body.String())
	}

	withoutPrincipal := httptest.NewRequest(http.MethodPost, "/records", strings.NewReader(`{"name":"Ada","email":"ada@example.com"}`))
	withoutPrincipal.Header.Set(IdempotencyHeader, "no-principal")
	res = httptest.NewRecorder()
	handler.ServeHTTP(res, withoutPrincipal)
	if res.Code != http.StatusUnauthorized || !strings.Contains(res.Body.String(), "authentication_required") {
		t.Fatalf("key without principal = %d %q, want 401 authentication_required", res.Code, res.Body.String())
	}
}

func TestHandlerWithoutIdempotencyKeyRemainsBackwardCompatible(t *testing.T) {
	store := NewStore()
	handler := NewHandler(store)
	body := `{"name":"Ada","email":"ada@example.com"}`
	if res := performRequest(handler, http.MethodPost, "/records", body); res.Code != http.StatusCreated {
		t.Fatalf("first create without key = %d %q, want 201", res.Code, res.Body.String())
	}
	if res := performRequest(handler, http.MethodPost, "/records", body); res.Code != http.StatusConflict {
		t.Fatalf("second create without key = %d %q, want 409 duplicate_record", res.Code, res.Body.String())
	}
	if len(store.records) != 1 {
		t.Fatalf("records without idempotency = %d, want 1", len(store.records))
	}
}

func TestHandlerMapsIdempotencyStorageErrors(t *testing.T) {
	for _, test := range []struct {
		name       string
		err        error
		status     int
		code       string
		retryAfter string
	}{
		{"conflict", ErrIdempotencyConflict, http.StatusConflict, "idempotency_key_reused", ""},
		{"in progress", ErrIdempotencyInProgress, http.StatusConflict, "idempotency_in_progress", "1"},
		{"invalid record", ErrInvalidRecord, http.StatusBadRequest, "invalid_record", ""},
		{"unavailable", ErrUnavailable, http.StatusServiceUnavailable, "storage_unavailable", ""},
		{"generic", errors.New("driver detail must not leak"), http.StatusInternalServerError, "internal_error", ""},
		{"empty result", nil, http.StatusInternalServerError, "internal_error", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := NewHandler(failedRepository{err: test.err})
			res := performIdempotentRequest(handler, http.MethodPost, "/records", `{"name":"Ada","email":"ada@example.com"}`, "error-key", 7)
			if res.Code != test.status || !strings.Contains(res.Body.String(), test.code) {
				t.Fatalf("response = %d %q, want %d %s", res.Code, res.Body.String(), test.status, test.code)
			}
			if strings.Contains(res.Body.String(), "driver detail") {
				t.Fatalf("response leaked storage detail: %q", res.Body.String())
			}
			if got := res.Header().Get("Retry-After"); got != test.retryAfter {
				t.Fatalf("Retry-After = %q, want %q", got, test.retryAfter)
			}
		})
	}
}

func TestStoreIdempotencyReplayConflictAndRetention(t *testing.T) {
	store := NewStore()
	clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return clock }
	ctx := context.Background()
	scope := IdempotencyKey{ActorKeyID: 7, Operation: OperationRecordCreate, Key: "retained-key"}

	first, err := store.CreateWithIdempotency(ctx, "Ada", "ada@example.com", scope)
	if err != nil || first.Replayed {
		t.Fatalf("first idempotent create = %+v, error = %v, want new result", first, err)
	}
	replay, err := store.CreateWithIdempotency(ctx, "Ada", "ada@example.com", scope)
	if err != nil || !replay.Replayed || string(replay.Body) != string(first.Body) {
		t.Fatalf("replay = %+v, error = %v, want stored result", replay, err)
	}
	if _, err := store.CreateWithIdempotency(ctx, "Grace", "grace@example.com", scope); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different payload error = %v, want ErrIdempotencyConflict", err)
	}

	clock = clock.Add(IdempotencyRetention + time.Second)
	afterExpiry, err := store.CreateWithIdempotency(ctx, "Grace", "grace@example.com", scope)
	if err != nil || afterExpiry.Replayed {
		t.Fatalf("create after retention = %+v, error = %v, want new result", afterExpiry, err)
	}
	if len(store.records) != 2 {
		t.Fatalf("records after retention reuse = %d, want 2", len(store.records))
	}
}

type failedRepository struct {
	err error
}

func (f failedRepository) Create(context.Context, string, string) (Record, error) {
	return Record{}, f.err
}

func (f failedRepository) BulkCreate(context.Context, []RecordInput) ([]Record, error) {
	return nil, f.err
}

func (f failedRepository) CreateWithIdempotency(context.Context, string, string, IdempotencyKey) (IdempotentResult, error) {
	return IdempotentResult{}, f.err
}

func (f failedRepository) BulkCreateWithIdempotency(context.Context, []RecordInput, IdempotencyKey) (IdempotentResult, error) {
	return IdempotentResult{}, f.err
}

func (f failedRepository) Get(context.Context, int64) (Record, error) {
	return Record{}, f.err
}

func (f failedRepository) List(context.Context, ListOptions) (ListResult, error) {
	return ListResult{}, f.err
}

func (f failedRepository) Update(context.Context, int64, UpdateInput) (Record, error) {
	return Record{}, f.err
}

func (f failedRepository) Delete(context.Context, int64) (Record, error) {
	return Record{}, f.err
}

func TestHandlerReturnsServiceUnavailableForStorageErrors(t *testing.T) {
	handler := NewHandler(failedRepository{err: ErrUnavailable})
	create := performRequest(handler, http.MethodPost, "/records", `{"name":"Ada","email":"ada@example.com"}`)
	if create.Code != http.StatusServiceUnavailable || !strings.Contains(create.Body.String(), "storage_unavailable") {
		t.Fatalf("create response = %d %q, want 503 storage_unavailable", create.Code, create.Body.String())
	}
	bulk := performRequest(handler, http.MethodPost, "/records/bulk", `{"records":[{"name":"Ada","email":"ada@example.com"}]}`)
	if bulk.Code != http.StatusServiceUnavailable || !strings.Contains(bulk.Body.String(), "storage_unavailable") {
		t.Fatalf("bulk create response = %d %q, want 503 storage_unavailable", bulk.Code, bulk.Body.String())
	}
	get := performRequest(handler, http.MethodGet, "/records/1", "")
	if get.Code != http.StatusServiceUnavailable || !strings.Contains(get.Body.String(), "storage_unavailable") {
		t.Fatalf("get response = %d %q, want 503 storage_unavailable", get.Code, get.Body.String())
	}
	patch := performRequest(handler, http.MethodPatch, "/records/1", `{"name":"Ada Byron"}`)
	if patch.Code != http.StatusServiceUnavailable || !strings.Contains(patch.Body.String(), "storage_unavailable") {
		t.Fatalf("patch response = %d %q, want 503 storage_unavailable", patch.Code, patch.Body.String())
	}
	delete := performRequest(handler, http.MethodDelete, "/records/1", "")
	if delete.Code != http.StatusServiceUnavailable || !strings.Contains(delete.Body.String(), "storage_unavailable") {
		t.Fatalf("delete response = %d %q, want 503 storage_unavailable", delete.Code, delete.Body.String())
	}
}

func TestHandlerReturnsNotFoundForMissingRecord(t *testing.T) {
	handler := NewHandler(NewStore())
	res := performRequest(handler, http.MethodGet, "/records/8", "")
	if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), "not_found") {
		t.Fatalf("missing record response = %d %q", res.Code, res.Body.String())
	}
}

func TestHandlerRejectsMalformedJSONAndUnknownFields(t *testing.T) {
	handler := NewHandler(NewStore())
	for _, body := range []string{`{"name":"Ada","email":"ada@example.com","extra":true}`, "{", `{"name":"Ada","email":"ada@example.com"} trailing`, `{"name":" ","email":"bad"}`} {
		res := performRequest(handler, http.MethodPost, "/records", body)
		if res.Code != http.StatusBadRequest {
			t.Errorf("body %q status = %d, want %d", body, res.Code, http.StatusBadRequest)
		}
		if res.Header().Get("Content-Type") != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", res.Header().Get("Content-Type"))
		}
	}
}

func TestHandlerRejectsOversizedRequest(t *testing.T) {
	handler := NewHandler(NewStore())
	body := `{"name":"` + strings.Repeat("a", maxRequestBody) + `","email":"ada@example.com"}`
	res := performRequest(handler, http.MethodPost, "/records", body)
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request status = %d, want %d", res.Code, http.StatusRequestEntityTooLarge)
	}
	if !strings.Contains(res.Body.String(), "request_too_large") {
		t.Fatalf("oversized request response = %q, want API error code", res.Body.String())
	}
}

func TestGetRejectsMalformedRecordIDs(t *testing.T) {
	handler := NewHandler(NewStore())
	for _, method := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		for _, id := range []string{"abc", "-1", "0", "1junk", "01", "1/extra", ""} {
			res := performRequest(handler, method, "/records/"+id, "")
			if res.Code != http.StatusBadRequest {
				t.Errorf("%s ID %q status = %d, want %d", method, id, res.Code, http.StatusBadRequest)
			}
			if !strings.Contains(res.Body.String(), "invalid_record_id") {
				t.Errorf("%s ID %q response = %q, want invalid_record_id", method, id, res.Body.String())
			}
		}
	}
}

func TestUnsupportedMethodsReturnJSON405AndAllow(t *testing.T) {
	for _, test := range []struct {
		method, path, allow string
	}{
		{http.MethodPut, "/records", "GET, POST"},
		{http.MethodDelete, "/records", "GET, POST"},
		{http.MethodPut, "/records/1", "GET, PATCH, DELETE"},
		{http.MethodPost, "/healthz", http.MethodGet},
	} {
		res := performRequest(NewHandler(NewStore()), test.method, test.path, "")
		if res.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s status = %d, want %d", test.method, test.path, res.Code, http.StatusMethodNotAllowed)
		}
		if got := res.Header().Get("Allow"); got != test.allow {
			t.Errorf("%s %s Allow = %q, want %q", test.method, test.path, got, test.allow)
		}
		if !strings.Contains(res.Body.String(), "method_not_allowed") {
			t.Errorf("%s %s body = %q, want API error code", test.method, test.path, res.Body.String())
		}
	}
}

func TestStoreListFiltersSortsAndPaginates(t *testing.T) {
	store := NewStore()
	clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time {
		current := clock
		clock = clock.Add(time.Minute)
		return current
	}
	create := func(name, email string) Record {
		t.Helper()
		record, err := store.Create(context.Background(), name, email)
		if err != nil {
			t.Fatalf("Create(%q) error = %v", name, err)
		}
		return record
	}
	ada := create("Ada Lovelace", "ada@example.com")
	grace := create("Grace Hopper", "grace@navy.example")
	alan := create("Alan Turing", "alan@example.com")
	katherine := create("Katherine Johnson", "katherine@nasa.example")

	first, err := store.List(context.Background(), ListOptions{Limit: 2})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(first.Records) != 2 || first.Records[0].ID != katherine.ID || first.Records[1].ID != alan.ID {
		t.Fatalf("first page = %+v, want katherine then alan", first.Records)
	}
	if first.Next == nil {
		t.Fatal("first page next cursor = nil, want a cursor")
	}
	second, err := store.List(context.Background(), ListOptions{Limit: 2, After: first.Next})
	if err != nil {
		t.Fatalf("second List() error = %v", err)
	}
	if len(second.Records) != 2 || second.Records[0].ID != grace.ID || second.Records[1].ID != ada.ID {
		t.Fatalf("second page = %+v, want grace then ada", second.Records)
	}
	if second.Next != nil {
		t.Fatalf("second page next cursor = %+v, want nil", second.Next)
	}

	ascending, err := store.List(context.Background(), ListOptions{Limit: 10, Ascending: true})
	if err != nil {
		t.Fatalf("ascending List() error = %v", err)
	}
	wantAscending := []int64{ada.ID, grace.ID, alan.ID, katherine.ID}
	for i, want := range wantAscending {
		if ascending.Records[i].ID != want {
			t.Fatalf("ascending record %d = %d, want %d", i, ascending.Records[i].ID, want)
		}
	}

	searched, err := store.List(context.Background(), ListOptions{Search: "EXAMPLE", Limit: 10})
	if err != nil {
		t.Fatalf("search List() error = %v", err)
	}
	if len(searched.Records) != 4 || searched.Records[0].ID != katherine.ID || searched.Records[1].ID != alan.ID || searched.Records[2].ID != grace.ID || searched.Records[3].ID != ada.ID {
		t.Fatalf("search results = %+v, want katherine, alan, grace, ada", searched.Records)
	}
	named, err := store.List(context.Background(), ListOptions{Name: "LOVELACE", Limit: 10})
	if err != nil || len(named.Records) != 1 || named.Records[0].ID != ada.ID {
		t.Fatalf("name filter = %+v, error = %v, want ada", named.Records, err)
	}
	emailed, err := store.List(context.Background(), ListOptions{Email: "NAVY", Limit: 10})
	if err != nil || len(emailed.Records) != 1 || emailed.Records[0].ID != grace.ID {
		t.Fatalf("email filter = %+v, error = %v, want grace", emailed.Records, err)
	}

	after := time.Date(2026, 1, 1, 12, 1, 0, 0, time.UTC)
	before := time.Date(2026, 1, 1, 12, 2, 0, 0, time.UTC)
	ranged, err := store.List(context.Background(), ListOptions{CreatedAfter: &after, CreatedBefore: &before, Limit: 10})
	if err != nil || len(ranged.Records) != 2 || ranged.Records[0].ID != alan.ID || ranged.Records[1].ID != grace.ID {
		t.Fatalf("created range = %+v, error = %v, want alan then grace", ranged.Records, err)
	}

	empty, err := store.List(context.Background(), ListOptions{Search: "nobody", Limit: 10})
	if err != nil || empty.Records == nil || len(empty.Records) != 0 || empty.Next != nil {
		t.Fatalf("empty List() = %+v, error = %v, want non-nil empty slice", empty, err)
	}
}

func TestStoreListBreaksTimestampTiesByID(t *testing.T) {
	store := NewStore()
	fixed := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return fixed }
	create := func(name, email string) Record {
		t.Helper()
		record, err := store.Create(context.Background(), name, email)
		if err != nil {
			t.Fatalf("Create(%q) error = %v", name, err)
		}
		return record
	}
	first := create("First", "first@example.com")
	second := create("Second", "second@example.com")
	third := create("Third", "third@example.com")

	descending, err := store.List(context.Background(), ListOptions{Limit: 2})
	if err != nil {
		t.Fatalf("descending List() error = %v", err)
	}
	if len(descending.Records) != 2 || descending.Records[0].ID != third.ID || descending.Records[1].ID != second.ID || descending.Next == nil {
		t.Fatalf("descending page = %+v, next = %+v, want third, second, and a cursor", descending.Records, descending.Next)
	}
	descendingNext, err := store.List(context.Background(), ListOptions{Limit: 2, After: descending.Next})
	if err != nil || len(descendingNext.Records) != 1 || descendingNext.Records[0].ID != first.ID {
		t.Fatalf("descending next page = %+v, error = %v, want first", descendingNext.Records, err)
	}

	ascending, err := store.List(context.Background(), ListOptions{Limit: 2, Ascending: true})
	if err != nil {
		t.Fatalf("ascending List() error = %v", err)
	}
	if len(ascending.Records) != 2 || ascending.Records[0].ID != first.ID || ascending.Records[1].ID != second.ID || ascending.Next == nil {
		t.Fatalf("ascending page = %+v, next = %+v, want first, second, and a cursor", ascending.Records, ascending.Next)
	}
	ascendingNext, err := store.List(context.Background(), ListOptions{Limit: 2, Ascending: true, After: ascending.Next})
	if err != nil || len(ascendingNext.Records) != 1 || ascendingNext.Records[0].ID != third.ID {
		t.Fatalf("ascending next page = %+v, error = %v, want third", ascendingNext.Records, err)
	}
}

func TestHandlerListsRecordsWithFiltersAndCursor(t *testing.T) {
	store := NewStore()
	clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time {
		current := clock
		clock = clock.Add(time.Minute)
		return current
	}
	for _, input := range []struct{ name, email string }{
		{"Ada Lovelace", "ada@example.com"},
		{"Grace Hopper", "grace@navy.example"},
		{"Alan Turing", "alan@example.com"},
		{"Katherine Johnson", "katherine@nasa.example"},
	} {
		if _, err := store.Create(context.Background(), input.name, input.email); err != nil {
			t.Fatalf("Create(%q) error = %v", input.name, err)
		}
	}
	handler := NewHandler(store)
	decodePage := func(res *httptest.ResponseRecorder) ([]Record, string) {
		t.Helper()
		var page struct {
			Records    []Record `json:"records"`
			NextCursor string   `json:"next_cursor"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode list response: %v", err)
		}
		return page.Records, page.NextCursor
	}

	first := performRequest(handler, http.MethodGet, "/records?limit=2&order=asc", "")
	if first.Code != http.StatusOK {
		t.Fatalf("GET /records = %d, want 200: %s", first.Code, first.Body)
	}
	records, cursor := decodePage(first)
	if len(records) != 2 || records[0].Name != "Ada Lovelace" || records[1].Name != "Grace Hopper" {
		t.Fatalf("first page = %+v", records)
	}
	if cursor == "" || records[0].CreatedAt.IsZero() {
		t.Fatalf("first page cursor = %q, created_at = %v", cursor, records[0].CreatedAt)
	}
	if _, err := decodeCursor(cursor); err != nil {
		t.Fatalf("next cursor does not round-trip: %v", err)
	}

	second := performRequest(handler, http.MethodGet, "/records?limit=2&order=asc&cursor="+cursor, "")
	if second.Code != http.StatusOK {
		t.Fatalf("GET /records cursor = %d, want 200: %s", second.Code, second.Body)
	}
	records, cursor = decodePage(second)
	if len(records) != 2 || records[0].Name != "Alan Turing" || records[1].Name != "Katherine Johnson" {
		t.Fatalf("second page = %+v", records)
	}
	if cursor != "" {
		t.Fatalf("second page cursor = %q, want empty", cursor)
	}

	searched := performRequest(handler, http.MethodGet, "/records?q=EXAMPLE", "")
	if searched.Code != http.StatusOK {
		t.Fatalf("GET /records?q = %d, want 200: %s", searched.Code, searched.Body)
	}
	records, _ = decodePage(searched)
	if len(records) != 4 {
		t.Fatalf("search returned %d records, want 4", len(records))
	}
	named := performRequest(handler, http.MethodGet, "/records?name=lovelace", "")
	if records, _ = decodePage(named); len(records) != 1 || records[0].Name != "Ada Lovelace" {
		t.Fatalf("name filter = %+v", records)
	}
	emailed := performRequest(handler, http.MethodGet, "/records?email=navy", "")
	if records, _ = decodePage(emailed); len(records) != 1 || records[0].Name != "Grace Hopper" {
		t.Fatalf("email filter = %+v", records)
	}
	ranged := performRequest(handler, http.MethodGet, "/records?created_after=2026-01-01T12:01:00Z&created_before=2026-01-01T12:02:00Z", "")
	if records, _ = decodePage(ranged); len(records) != 2 || records[0].Name != "Alan Turing" || records[1].Name != "Grace Hopper" {
		t.Fatalf("created range = %+v", records)
	}

	empty := performRequest(handler, http.MethodGet, "/records?q=nobody", "")
	if empty.Code != http.StatusOK || !strings.Contains(empty.Body.String(), `"records":[]`) || strings.Contains(empty.Body.String(), "next_cursor") {
		t.Fatalf("empty list = %d %q, want records:[] without next_cursor", empty.Code, empty.Body.String())
	}
}

func TestHandlerRejectsInvalidListQueries(t *testing.T) {
	handler := NewHandler(NewStore())
	tests := []struct {
		query string
		code  string
	}{
		{"?limit=0", "invalid_limit"},
		{"?limit=201", "invalid_limit"},
		{"?limit=abc", "invalid_limit"},
		{"?limit=1&limit=2", "invalid_query"},
		{"?unknown=1", "invalid_query"},
		{"?cursor=bad", "invalid_cursor"},
		{"?order=sideways", "invalid_order"},
		{"?created_after=not-a-time", "invalid_timestamp"},
		{"?created_after=2026-01-02T00:00:00Z&created_before=2026-01-01T00:00:00Z", "invalid_time_range"},
		{"?q=" + strings.Repeat("a", maxFilterLength+1), "invalid_query"},
	}
	for _, test := range tests {
		res := performRequest(handler, http.MethodGet, "/records"+test.query, "")
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), test.code) {
			t.Errorf("GET /records%s = %d %q, want 400 %s", test.query, res.Code, res.Body.String(), test.code)
		}
	}
}

func TestHandlerReturnsServiceUnavailableForListStorageErrors(t *testing.T) {
	handler := NewHandler(failedRepository{err: ErrUnavailable})
	res := performRequest(handler, http.MethodGet, "/records", "")
	if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), "storage_unavailable") {
		t.Fatalf("list response = %d %q, want 503 storage_unavailable", res.Code, res.Body.String())
	}
}

func TestHealthAndUnknownRoute(t *testing.T) {
	handler := NewHandler(NewStore())
	health := performRequest(handler, http.MethodGet, "/healthz", "")
	if health.Code != http.StatusOK {
		t.Fatalf("health status = %d, want %d", health.Code, http.StatusOK)
	}
	unknown := performRequest(handler, http.MethodGet, "/unknown", "")
	if unknown.Code != http.StatusNotFound || !strings.Contains(unknown.Body.String(), "not_found") {
		t.Fatalf("unknown route response = %d %q", unknown.Code, unknown.Body.String())
	}
}
