package audit

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeStore struct {
	events  []Event
	options ListOptions
	err     error
}

func (f *fakeStore) ListEvents(_ context.Context, options ListOptions) ([]Event, error) {
	f.options = options
	return f.events, f.err
}
func TestHandlerListsAuditEventsWithBoundedPaginationAndFilters(t *testing.T) {
	actor, resource := int64(8), int64(42)
	event := Event{ID: 12, OccurredAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), ActorKeyID: &actor, Action: "record.created", ResourceType: "record", ResourceID: &resource, Details: map[string]string{}, RequestID: "0123456789abcdef0123456789abcdef", Outcome: OutcomeSuccess}
	store := &fakeStore{events: []Event{event}}
	res := httptest.NewRecorder()
	NewHandler(store).ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/audit-logs?limit=20&before_id=15&action=record.created&resource_type=record&actor_key_id=8&outcome=success&since=2026-01-01T00:00:00Z&until=2026-01-02T00:00:00Z", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", res.Code, res.Body)
	}
	options := store.options
	if options.Limit != 20 || options.BeforeID != 15 || options.Action != "record.created" || options.ResourceType != "record" || options.Outcome != OutcomeSuccess {
		t.Fatalf("options = %+v, want limit/before/action/resource/outcome filters", options)
	}
	if options.ActorKeyID == nil || *options.ActorKeyID != 8 {
		t.Fatalf("actor filter = %v, want 8", options.ActorKeyID)
	}
	if options.Since == nil || options.Until == nil || options.Since.Format(time.RFC3339) != "2026-01-01T00:00:00Z" || options.Until.Format(time.RFC3339) != "2026-01-02T00:00:00Z" {
		t.Fatalf("time filters = %v/%v, want since/until", options.Since, options.Until)
	}
	for _, want := range []string{"record.created", "actor_key_id", "42", "request_id", "0123456789abcdef0123456789abcdef", "outcome", "success"} {
		if !strings.Contains(res.Body.String(), want) {
			t.Errorf("response %q missing %q", res.Body.String(), want)
		}
	}

	defaultStore := &fakeStore{}
	defaultRes := httptest.NewRecorder()
	NewHandler(defaultStore).ServeHTTP(defaultRes, httptest.NewRequest(http.MethodGet, "/audit-logs", nil))
	if defaultRes.Code != http.StatusOK || defaultStore.options.Limit != DefaultPageSize {
		t.Fatalf("default status=%d limit=%d, want 200/%d", defaultRes.Code, defaultStore.options.Limit, DefaultPageSize)
	}
}
func TestHandlerRejectsInvalidPaginationFiltersAndMethods(t *testing.T) {
	for _, test := range []struct{ method, path, code string }{
		{http.MethodGet, "/audit-logs?limit=501", "invalid_limit"},
		{http.MethodGet, "/audit-logs?limit=0", "invalid_limit"},
		{http.MethodGet, "/audit-logs?before_id=01", "invalid_before_id"},
		{http.MethodGet, "/audit-logs?action=", "invalid_action"},
		{http.MethodGet, "/audit-logs?action=" + strings.Repeat("a", 101), "invalid_action"},
		{http.MethodGet, "/audit-logs?resource_type=bogus", "invalid_resource_type"},
		{http.MethodGet, "/audit-logs?actor_key_id=0", "invalid_actor_key_id"},
		{http.MethodGet, "/audit-logs?outcome=bogus", "invalid_outcome"},
		{http.MethodGet, "/audit-logs?since=bad", "invalid_since"},
		{http.MethodGet, "/audit-logs?until=bad", "invalid_until"},
		{http.MethodGet, "/audit-logs?since=2026-01-02T00:00:00Z&until=2026-01-01T00:00:00Z", "invalid_time_range"},
		{http.MethodGet, "/audit-logs?unknown=1", "invalid_query"},
		{http.MethodGet, "/audit-logs?limit=1&limit=2", "invalid_query"},
		{http.MethodPost, "/audit-logs", "method_not_allowed"},
	} {
		res := httptest.NewRecorder()
		NewHandler(&fakeStore{}).ServeHTTP(res, httptest.NewRequest(test.method, test.path, nil))
		if res.Code != http.StatusBadRequest && res.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s status=%d", test.method, test.path, res.Code)
		}
		if !strings.Contains(res.Body.String(), test.code) {
			t.Errorf("%s %s body=%q want %q", test.method, test.path, res.Body.String(), test.code)
		}
	}
}
func TestHandlerReturnsUnavailableWithoutDatabaseDetails(t *testing.T) {
	res := httptest.NewRecorder()
	NewHandler(&fakeStore{err: errors.New("connection string contains secret")}).ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/audit-logs", nil))
	if res.Code != http.StatusServiceUnavailable || strings.Contains(res.Body.String(), "secret") {
		t.Fatalf("response=%d %q", res.Code, res.Body.String())
	}
}
