package records

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

func TestStoreHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	store := NewStore()
	if _, err := store.Create(ctx, "Ada", "ada@example.com"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Create() error = %v, want context.Canceled", err)
	}
	if _, err := store.Get(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get() error = %v, want context.Canceled", err)
	}
	if _, err := store.List(ctx, ListOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("List() error = %v, want context.Canceled", err)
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

type failedRepository struct {
	err error
}

func (f failedRepository) Create(context.Context, string, string) (Record, error) {
	return Record{}, f.err
}

func (f failedRepository) Get(context.Context, int64) (Record, error) {
	return Record{}, f.err
}

func (f failedRepository) List(context.Context, ListOptions) (ListResult, error) {
	return ListResult{}, f.err
}

func TestHandlerReturnsServiceUnavailableForStorageErrors(t *testing.T) {
	handler := NewHandler(failedRepository{err: ErrUnavailable})
	create := performRequest(handler, http.MethodPost, "/records", `{"name":"Ada","email":"ada@example.com"}`)
	if create.Code != http.StatusServiceUnavailable || !strings.Contains(create.Body.String(), "storage_unavailable") {
		t.Fatalf("create response = %d %q, want 503 storage_unavailable", create.Code, create.Body.String())
	}
	get := performRequest(handler, http.MethodGet, "/records/1", "")
	if get.Code != http.StatusServiceUnavailable || !strings.Contains(get.Body.String(), "storage_unavailable") {
		t.Fatalf("get response = %d %q, want 503 storage_unavailable", get.Code, get.Body.String())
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
	for _, id := range []string{"abc", "-1", "0", "1junk", "01", "1/extra", ""} {
		res := performRequest(handler, http.MethodGet, "/records/"+id, "")
		if res.Code != http.StatusBadRequest {
			t.Errorf("ID %q status = %d, want %d", id, res.Code, http.StatusBadRequest)
		}
		if !strings.Contains(res.Body.String(), "invalid_record_id") {
			t.Errorf("ID %q response = %q, want invalid_record_id", id, res.Body.String())
		}
	}
}

func TestUnsupportedMethodsReturnJSON405AndAllow(t *testing.T) {
	for _, test := range []struct {
		method, path, allow string
	}{
		{http.MethodPut, "/records", "GET, POST"},
		{http.MethodPatch, "/records/1", http.MethodGet},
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
