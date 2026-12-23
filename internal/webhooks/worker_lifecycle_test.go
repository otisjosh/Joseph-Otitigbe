package webhooks

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type shutdownStore struct {
	*fakeWorkerStore
	jobs         []DeliveryJob
	claimCalls   atomic.Int32
	completeCall atomic.Int32
	failCalls    atomic.Int32
	claimStarted chan struct{}
	claimRelease <-chan struct{}
	startOnce    sync.Once
}

func (s *shutdownStore) ClaimDeliveries(ctx context.Context, _ int, _ time.Duration) ([]DeliveryJob, error) {
	call := s.claimCalls.Add(1)
	if s.claimStarted != nil {
		s.startOnce.Do(func() { close(s.claimStarted) })
	}
	if s.claimRelease != nil && call == 1 {
		select {
		case <-s.claimRelease:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if call > 1 {
		return nil, nil
	}
	return s.jobs, nil
}

func (s *shutdownStore) CompleteDelivery(context.Context, int64, string) error {
	s.completeCall.Add(1)
	return nil
}

func (s *shutdownStore) FailDelivery(context.Context, int64, string, time.Time, string, bool) error {
	s.failCalls.Add(1)
	return nil
}

func testLifecycleStore(jobs ...DeliveryJob) *shutdownStore {
	return &shutdownStore{
		fakeWorkerStore: &fakeWorkerStore{},
		jobs:            jobs,
		claimStarted:    make(chan struct{}),
	}
}

func lifecycleWorker(store Store, client HTTPDoer, shutdownTimeout time.Duration) *Worker {
	return newWorker(store, discardLogger(), client, WorkerConfig{
		PollInterval:    10 * time.Millisecond,
		ShutdownTimeout: shutdownTimeout,
		LeaseDuration:   time.Minute,
	})
}

func waitChannel(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestWorkerShutdownWithoutInFlightDeliveries(t *testing.T) {
	store := testLifecycleStore()
	worker := lifecycleWorker(store, nil, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx)
	}()
	waitChannel(t, store.claimStartedOrCreate(), "worker claim loop")
	cancel()
	waitChannel(t, done, "worker shutdown")
	if store.completeCall.Load() != 0 || store.failCalls.Load() != 0 {
		t.Fatalf("completed=%d failed=%d, want no delivery updates", store.completeCall.Load(), store.failCalls.Load())
	}
}

func (s *shutdownStore) claimStartedOrCreate() <-chan struct{} {
	if s.claimStarted == nil {
		s.claimStarted = make(chan struct{})
	}
	return s.claimStarted
}

func TestWorkerShutdownWaitsForInFlightDelivery(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	store := testLifecycleStore(DeliveryJob{
		Delivery:   Delivery{ID: 21, EndpointID: 8, EventType: EventRecordCreated, Attempts: 1},
		URL:        server.URL,
		Secret:     "not-a-real-secret",
		Payload:    []byte(`{}`),
		ClaimToken: "claim-a",
	})
	worker := lifecycleWorker(store, server.Client(), 2*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx)
	}()

	waitChannel(t, started, "delivery request")
	cancel()
	select {
	case <-done:
		t.Fatal("worker returned before the in-flight delivery finished")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	waitChannel(t, done, "graceful worker shutdown")
	if store.completeCall.Load() != 1 || store.failCalls.Load() != 0 {
		t.Fatalf("completed=%d failed=%d, want one completion", store.completeCall.Load(), store.failCalls.Load())
	}
}

type blockingDoer struct {
	started  chan struct{}
	canceled chan struct{}
}

func (d *blockingDoer) Do(request *http.Request) (*http.Response, error) {
	close(d.started)
	<-request.Context().Done()
	close(d.canceled)
	return nil, request.Context().Err()
}

func TestWorkerShutdownTimeoutCancelsBlockedDelivery(t *testing.T) {
	client := &blockingDoer{started: make(chan struct{}), canceled: make(chan struct{})}
	store := testLifecycleStore(DeliveryJob{
		Delivery:   Delivery{ID: 22, EndpointID: 8, EventType: EventRecordCreated, Attempts: 1},
		URL:        "https://example.test/hook",
		Secret:     "not-a-real-secret",
		Payload:    []byte(`{}`),
		ClaimToken: "claim-b",
	})
	worker := lifecycleWorker(store, client, 50*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx)
	}()

	waitChannel(t, client.started, "blocked delivery request")
	cancel()
	waitChannel(t, done, "timed-out worker shutdown")
	waitChannel(t, client.canceled, "delivery request cancellation")
	if store.completeCall.Load() != 0 || store.failCalls.Load() != 0 {
		t.Fatalf("completed=%d failed=%d, want unfinished claim left alone", store.completeCall.Load(), store.failCalls.Load())
	}
}

func TestWorkerStopsClaimingAfterShutdownStarts(t *testing.T) {
	claimRelease := make(chan struct{})
	store := &shutdownStore{
		fakeWorkerStore: &fakeWorkerStore{},
		claimStarted:    make(chan struct{}),
		claimRelease:    claimRelease,
	}
	worker := lifecycleWorker(store, nil, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx)
	}()

	waitChannel(t, store.claimStarted, "first blocked claim")
	cancel()
	waitChannel(t, done, "worker shutdown with blocked claim")
	claimsAtShutdown := store.claimCalls.Load()
	time.Sleep(50 * time.Millisecond)
	if got := store.claimCalls.Load(); got != claimsAtShutdown || got != 1 {
		t.Fatalf("claim calls = %d after shutdown, want 1", got)
	}
}

func TestWorkerRepeatedRunAndShutdownIsSafe(t *testing.T) {
	store := testLifecycleStore()
	worker := lifecycleWorker(store, nil, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{}, 2)
	go func() {
		worker.Run(ctx)
		done <- struct{}{}
	}()
	go func() {
		worker.Run(ctx)
		done <- struct{}{}
	}()
	waitChannel(t, done, "first repeated shutdown")
	waitChannel(t, done, "second repeated shutdown")
}

func TestWorkerTreatsLostClaimAsNonFatal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	store := &lostClaimStore{shutdownStore: testLifecycleStore(DeliveryJob{
		Delivery:   Delivery{ID: 23, EndpointID: 8, EventType: EventRecordCreated, Attempts: 1},
		URL:        server.URL,
		Secret:     "not-a-real-secret",
		Payload:    []byte(`{}`),
		ClaimToken: "stale-token",
	})}
	worker := lifecycleWorker(store, server.Client(), time.Second)
	worker.drain(context.Background())
	if store.failCalls.Load() != 0 {
		t.Fatalf("fail calls = %d, want none for a lost claim", store.failCalls.Load())
	}
}

type lostClaimStore struct {
	*shutdownStore
}

func (s *lostClaimStore) CompleteDelivery(context.Context, int64, string) error {
	return errors.Join(ErrClaimLost, errors.New("claim was superseded"))
}
