package webhooks

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/otisjosh/Joseph-Otitigbe/internal/observability"
)

type fakeLifecycleMetrics struct {
	mu            sync.Mutex
	attempts      map[string]int
	succeeded     map[string]int
	failed        map[string]int
	retries       map[string]int
	workerStarted int
	workerStopped int
	inFlight      int64
	outstanding   int64
	claimFailures int
}

func newFakeLifecycleMetrics() *fakeLifecycleMetrics {
	return &fakeLifecycleMetrics{
		attempts:  make(map[string]int),
		succeeded: make(map[string]int),
		failed:    make(map[string]int),
		retries:   make(map[string]int),
	}
}

func (m *fakeLifecycleMetrics) DeliveryAttempt(eventType string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempts[eventType]++
}
func (m *fakeLifecycleMetrics) DeliverySucceeded(eventType string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.succeeded[eventType]++
}
func (m *fakeLifecycleMetrics) DeliveryFailed(eventType string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failed[eventType]++
}
func (m *fakeLifecycleMetrics) DeliveryRetry(eventType string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retries[eventType]++
}
func (m *fakeLifecycleMetrics) WorkerStarted() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.workerStarted++
}
func (m *fakeLifecycleMetrics) WorkerStopped() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.workerStopped++
}
func (m *fakeLifecycleMetrics) WorkerInFlight(count int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inFlight = count
}
func (m *fakeLifecycleMetrics) WorkerOutstanding(count int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.outstanding = count
}
func (m *fakeLifecycleMetrics) WorkerClaimFailed() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.claimFailures++
}

func runMetricsDelivery(t *testing.T, status int, store Store) *fakeLifecycleMetrics {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)

	if fake, ok := store.(*fakeWorkerStore); ok {
		for i := range fake.jobs {
			fake.jobs[i].URL = server.URL
		}
	}
	worker := NewWorker(store, discardLogger(), server.Client())
	metrics := newFakeLifecycleMetrics()
	worker.SetMetrics(metrics)
	worker.drain(context.Background())
	return metrics
}

func TestWorkerMetricsPersistedSuccess(t *testing.T) {
	store := &fakeWorkerStore{jobs: []DeliveryJob{{
		Delivery: Delivery{ID: 101, EventType: EventRecordCreated, Attempts: 1},
		URL:      "https://example.test/hook",
		Payload:  []byte(`{}`),
	}}}
	metrics := runMetricsDelivery(t, http.StatusNoContent, store)
	if metrics.attempts[EventRecordCreated] != 1 || metrics.succeeded[EventRecordCreated] != 1 {
		t.Fatalf("attempts=%v succeeded=%v, want one persisted success", metrics.attempts, metrics.succeeded)
	}
	if metrics.failed[EventRecordCreated] != 0 || metrics.retries[EventRecordCreated] != 0 {
		t.Fatalf("failed=%v retries=%v, want no failure outcomes", metrics.failed, metrics.retries)
	}
}

func TestWorkerMetricsRetryAndTerminalFailure(t *testing.T) {
	retryStore := &fakeWorkerStore{jobs: []DeliveryJob{{
		Delivery: Delivery{ID: 102, EventType: EventRecordUpdated, Attempts: 1},
		URL:      "https://example.test/hook",
		Payload:  []byte(`{}`),
	}}}
	retry := runMetricsDelivery(t, http.StatusInternalServerError, retryStore)
	if retry.attempts[EventRecordUpdated] != 1 || retry.retries[EventRecordUpdated] != 1 || retry.failed[EventRecordUpdated] != 0 {
		t.Fatalf("retry metrics = attempts:%v retries:%v failed:%v", retry.attempts, retry.retries, retry.failed)
	}

	failedStore := &fakeWorkerStore{jobs: []DeliveryJob{{
		Delivery: Delivery{ID: 103, EventType: EventRecordDeleted, Attempts: 1},
		URL:      "https://example.test/hook",
		Payload:  []byte(`{}`),
	}}}
	failed := runMetricsDelivery(t, http.StatusBadRequest, failedStore)
	if failed.attempts[EventRecordDeleted] != 1 || failed.failed[EventRecordDeleted] != 1 || failed.retries[EventRecordDeleted] != 0 {
		t.Fatalf("terminal metrics = attempts:%v retries:%v failed:%v", failed.attempts, failed.retries, failed.failed)
	}
}

func TestWorkerMetricsDoNotCountUnpersistedCompletion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	store := &lostClaimStore{shutdownStore: testLifecycleStore(DeliveryJob{
		Delivery:   Delivery{ID: 104, EventType: EventRecordCreated, Attempts: 1},
		URL:        server.URL,
		Payload:    []byte(`{}`),
		ClaimToken: "stale-token",
	})}
	worker := NewWorker(store, discardLogger(), server.Client())
	metrics := newFakeLifecycleMetrics()
	worker.SetMetrics(metrics)
	worker.drain(context.Background())
	if metrics.attempts[EventRecordCreated] != 1 || metrics.succeeded[EventRecordCreated] != 0 {
		t.Fatalf("attempts=%v succeeded=%v, want an attempt without a persisted success", metrics.attempts, metrics.succeeded)
	}
}

func TestWorkerMetricsClaimFailureAndLifecycle(t *testing.T) {
	store := &fakeWorkerStore{claimErr: errors.New("database unavailable")}
	worker := NewWorker(store, discardLogger(), nil)
	metrics := newFakeLifecycleMetrics()
	worker.SetMetrics(metrics)
	worker.drain(context.Background())
	if metrics.claimFailures != 1 || metrics.workerStarted != 0 {
		t.Fatalf("claim failures=%d worker started=%d, want one claim failure", metrics.claimFailures, metrics.workerStarted)
	}

	runStore := testLifecycleStore()
	runWorker := NewWorker(runStore, discardLogger(), nil)
	runWorker.SetMetrics(metrics)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runWorker.Run(ctx)
	}()
	waitChannel(t, runStore.claimStartedOrCreate(), "worker metrics claim loop")
	cancel()
	waitChannel(t, done, "worker metrics shutdown")
	if metrics.workerStarted != 1 || metrics.workerStopped != 1 {
		t.Fatalf("worker started=%d stopped=%d, want one lifecycle", metrics.workerStarted, metrics.workerStopped)
	}
}

func TestWorkerTypedNilMetricsIsSafe(t *testing.T) {
	var metrics *observability.Metrics
	store := testLifecycleStore()
	worker := NewWorker(store, discardLogger(), nil)
	worker.SetMetrics(metrics)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx)
	}()
	waitChannel(t, store.claimStartedOrCreate(), "typed-nil metrics claim loop")
	cancel()
	waitChannel(t, done, "typed-nil metrics shutdown")
}
