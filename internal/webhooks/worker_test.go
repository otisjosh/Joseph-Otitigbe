package webhooks

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeFailure struct {
	id        int64
	next      time.Time
	lastError string
	final     bool
}

type fakeWorkerStore struct {
	jobs       []DeliveryJob
	claimCalls int
	claimErr   error
	completed  []int64
	failures   []fakeFailure
}

func (s *fakeWorkerStore) CreateEndpoint(context.Context, Endpoint, string) (Endpoint, error) {
	return Endpoint{}, nil
}
func (s *fakeWorkerStore) ListEndpoints(context.Context) ([]Endpoint, error) { return nil, nil }
func (s *fakeWorkerStore) GetEndpoint(context.Context, int64) (Endpoint, error) {
	return Endpoint{}, nil
}
func (s *fakeWorkerStore) UpdateEndpoint(context.Context, int64, EndpointUpdate, *int64) (Endpoint, error) {
	return Endpoint{}, nil
}
func (s *fakeWorkerStore) RotateEndpointSecret(context.Context, int64, string, *int64) (Endpoint, error) {
	return Endpoint{}, nil
}
func (s *fakeWorkerStore) DeleteEndpoint(context.Context, int64, *int64) (Endpoint, error) {
	return Endpoint{}, nil
}
func (s *fakeWorkerStore) ListDeliveries(context.Context, int64, int) ([]Delivery, error) {
	return nil, nil
}
func (s *fakeWorkerStore) ReplayDelivery(context.Context, int64, int64) (Delivery, error) {
	return Delivery{}, nil
}
func (s *fakeWorkerStore) ClaimDeliveries(context.Context, int, time.Duration) ([]DeliveryJob, error) {
	if s.claimErr != nil {
		return nil, s.claimErr
	}
	if s.claimCalls > 0 {
		return nil, nil
	}
	s.claimCalls++
	return s.jobs, nil
}
func (s *fakeWorkerStore) CompleteDelivery(_ context.Context, id int64, _ string) error {
	s.completed = append(s.completed, id)
	return nil
}
func (s *fakeWorkerStore) FailDelivery(_ context.Context, id int64, _ string, next time.Time, lastError string, final bool) error {
	s.failures = append(s.failures, fakeFailure{id: id, next: next, lastError: lastError, final: final})
	return nil
}

type errorDoer struct {
	err error
}

func (d errorDoer) Do(*http.Request) (*http.Response, error) {
	return nil, d.err
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestWorkerDeliversSignedPayload(t *testing.T) {
	fixed := time.Unix(1700000000, 0).UTC()
	payload := []byte(`{"hello":"world"}`)
	var receivedMethod string
	var receivedHeaders http.Header
	var receivedBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedMethod = r.Method
		receivedHeaders = r.Header.Clone()
		body, _ := io.ReadAll(r.Body)
		receivedBody = string(body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	store := &fakeWorkerStore{jobs: []DeliveryJob{{
		Delivery: Delivery{ID: 7, EndpointID: 3, EventType: EventRecordCreated, Attempts: 1},
		URL:      server.URL,
		Secret:   "test-secret",
		Payload:  payload,
	}}}
	worker := NewWorker(store, discardLogger(), server.Client())
	worker.now = func() time.Time { return fixed }
	worker.drain(context.Background())

	if len(store.completed) != 1 || store.completed[0] != 7 {
		t.Fatalf("completed = %v, want [7]", store.completed)
	}
	if len(store.failures) != 0 {
		t.Fatalf("failures = %+v, want none", store.failures)
	}
	if receivedMethod != http.MethodPost {
		t.Fatalf("method = %q, want POST", receivedMethod)
	}
	if receivedHeaders.Get(HeaderEvent) != EventRecordCreated || receivedHeaders.Get(HeaderDelivery) != "7" {
		t.Fatalf("event/delivery headers = %q/%q", receivedHeaders.Get(HeaderEvent), receivedHeaders.Get(HeaderDelivery))
	}
	if receivedHeaders.Get(HeaderTimestamp) != "1700000000" {
		t.Fatalf("timestamp header = %q, want 1700000000", receivedHeaders.Get(HeaderTimestamp))
	}
	if receivedHeaders.Get(HeaderSignature) != Sign("test-secret", fixed, payload) {
		t.Fatalf("signature header = %q, want %q", receivedHeaders.Get(HeaderSignature), Sign("test-secret", fixed, payload))
	}
	if receivedHeaders.Get("User-Agent") != UserAgent {
		t.Fatalf("user agent = %q, want %q", receivedHeaders.Get("User-Agent"), UserAgent)
	}
	if receivedBody != string(payload) {
		t.Fatalf("body = %q, want %q", receivedBody, payload)
	}
}

func TestWorkerRetriesServerError(t *testing.T) {
	fixed := time.Unix(1700000000, 0).UTC()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "try later", http.StatusInternalServerError)
	}))
	defer server.Close()

	store := &fakeWorkerStore{jobs: []DeliveryJob{{
		Delivery: Delivery{ID: 9, EndpointID: 4, EventType: EventRecordCreated, Attempts: 1},
		URL:      server.URL,
		Secret:   "test-secret",
		Payload:  []byte(`{}`),
	}}}
	worker := NewWorker(store, discardLogger(), server.Client())
	worker.now = func() time.Time { return fixed }
	worker.drain(context.Background())

	if len(store.failures) != 1 {
		t.Fatalf("failures = %+v, want one", store.failures)
	}
	failure := store.failures[0]
	if failure.final {
		t.Fatalf("failure = %+v, want a retry", failure)
	}
	if !failure.next.Equal(fixed.Add(10 * time.Second)) {
		t.Fatalf("next attempt = %v, want %v", failure.next, fixed.Add(10*time.Second))
	}
	if !strings.Contains(failure.lastError, "500") {
		t.Fatalf("last error = %q, want HTTP status", failure.lastError)
	}
}

func TestWorkerFailsPermanentClientError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer server.Close()

	store := &fakeWorkerStore{jobs: []DeliveryJob{{
		Delivery: Delivery{ID: 10, EndpointID: 4, EventType: EventRecordCreated, Attempts: 1},
		URL:      server.URL,
		Secret:   "test-secret",
		Payload:  []byte(`{}`),
	}}}
	worker := NewWorker(store, discardLogger(), server.Client())
	worker.drain(context.Background())

	if len(store.failures) != 1 || !store.failures[0].final {
		t.Fatalf("failures = %+v, want one final failure", store.failures)
	}
}

func TestWorkerStopsAfterMaxAttempts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "try later", http.StatusInternalServerError)
	}))
	defer server.Close()

	store := &fakeWorkerStore{jobs: []DeliveryJob{{
		Delivery: Delivery{ID: 11, EndpointID: 4, EventType: EventRecordCreated, Attempts: MaxAttempts},
		URL:      server.URL,
		Secret:   "test-secret",
		Payload:  []byte(`{}`),
	}}}
	worker := NewWorker(store, discardLogger(), server.Client())
	worker.drain(context.Background())

	if len(store.failures) != 1 || !store.failures[0].final {
		t.Fatalf("failures = %+v, want one final failure", store.failures)
	}
}

func TestWorkerRetriesNetworkError(t *testing.T) {
	fixed := time.Unix(1700000000, 0).UTC()
	store := &fakeWorkerStore{jobs: []DeliveryJob{{
		Delivery: Delivery{ID: 12, EndpointID: 4, EventType: EventRecordCreated, Attempts: 2},
		URL:      "https://example.com/hook",
		Secret:   "test-secret",
		Payload:  []byte(`{}`),
	}}}
	worker := NewWorker(store, discardLogger(), errorDoer{err: errors.New("network down")})
	worker.now = func() time.Time { return fixed }
	worker.drain(context.Background())

	if len(store.failures) != 1 || store.failures[0].final {
		t.Fatalf("failures = %+v, want one retry", store.failures)
	}
	if !store.failures[0].next.Equal(fixed.Add(20 * time.Second)) {
		t.Fatalf("next attempt = %v, want %v", store.failures[0].next, fixed.Add(20*time.Second))
	}
	if strings.Contains(store.failures[0].lastError, "test-secret") {
		t.Fatal("last error leaked the signing secret")
	}
}

func TestWorkerRetriesTooManyRequests(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}))
	defer server.Close()

	store := &fakeWorkerStore{jobs: []DeliveryJob{{
		Delivery: Delivery{ID: 13, EndpointID: 4, EventType: EventRecordCreated, Attempts: 1},
		URL:      server.URL,
		Secret:   "test-secret",
		Payload:  []byte(`{}`),
	}}}
	worker := NewWorker(store, discardLogger(), server.Client())
	worker.drain(context.Background())

	if len(store.failures) != 1 || store.failures[0].final {
		t.Fatalf("failures = %+v, want one retry", store.failures)
	}
}

func TestWorkerDoesNotFollowRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer server.Close()

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	store := &fakeWorkerStore{jobs: []DeliveryJob{{
		Delivery: Delivery{ID: 14, EndpointID: 4, EventType: EventRecordCreated, Attempts: 1},
		URL:      server.URL,
		Secret:   "test-secret",
		Payload:  []byte(`{}`),
	}}}
	worker := NewWorker(store, discardLogger(), client)
	worker.drain(context.Background())

	if len(store.failures) != 1 || !store.failures[0].final {
		t.Fatalf("failures = %+v, want one final failure", store.failures)
	}
}
