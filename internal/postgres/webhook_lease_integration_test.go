package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

func newLeaseTestDelivery(t *testing.T, ctx context.Context, store *WebhookStore, recordStore *Store) (webhooks.Endpoint, webhooks.Delivery) {
	t.Helper()
	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Lease test",
		URL:        "https://example.test/hooks/lease",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	if _, err := recordStore.Create(ctx, "Lease", fmt.Sprintf("lease-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create record error = %v", err)
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("ListDeliveries() = %+v, error = %v, want one delivery", deliveries, err)
	}
	return endpoint, deliveries[0]
}

func TestWebhookExpiredClaimCanBeReclaimedAfterWorkerTermination(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)
	endpoint, delivery := newLeaseTestDelivery(t, ctx, store, recordStore)

	firstJobs, err := store.ClaimDeliveries(ctx, 10, 50*time.Millisecond)
	if err != nil || len(firstJobs) != 1 {
		t.Fatalf("first ClaimDeliveries() = %+v, error = %v, want one job", firstJobs, err)
	}
	first := firstJobs[0]
	if first.ClaimToken == "" {
		t.Fatal("first claim token is empty")
	}
	// Simulate process termination: no completion or failure follows the claim.
	time.Sleep(120 * time.Millisecond)

	secondJobs, err := store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(secondJobs) != 1 {
		t.Fatalf("recovery ClaimDeliveries() = %+v, error = %v, want one job", secondJobs, err)
	}
	second := secondJobs[0]
	if second.ID != first.ID || second.ClaimToken == "" || second.ClaimToken == first.ClaimToken || second.Attempts != first.Attempts+1 {
		t.Fatalf("recovered job = %+v, first = %+v, want a new token and incremented attempt", second, first)
	}
	if err := store.CompleteDelivery(ctx, second.ID, second.ClaimToken); err != nil {
		t.Fatalf("CompleteDelivery(recovered) error = %v", err)
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].ID != delivery.ID || deliveries[0].Status != "succeeded" {
		t.Fatalf("deliveries after recovery = %+v, error = %v, want succeeded delivery", deliveries, err)
	}
}

func TestWebhookStaleClaimantCannotOverwriteNewerClaim(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)
	endpoint, _ := newLeaseTestDelivery(t, ctx, store, recordStore)

	firstJobs, err := store.ClaimDeliveries(ctx, 10, 50*time.Millisecond)
	if err != nil || len(firstJobs) != 1 {
		t.Fatalf("first ClaimDeliveries() = %+v, error = %v, want one job", firstJobs, err)
	}
	first := firstJobs[0]
	time.Sleep(120 * time.Millisecond)
	secondJobs, err := store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(secondJobs) != 1 {
		t.Fatalf("second ClaimDeliveries() = %+v, error = %v, want one job", secondJobs, err)
	}
	second := secondJobs[0]

	if err := store.CompleteDelivery(ctx, first.ID, first.ClaimToken); !errors.Is(err, webhooks.ErrClaimLost) {
		t.Fatalf("stale CompleteDelivery() error = %v, want ErrClaimLost", err)
	}
	if err := store.FailDelivery(ctx, first.ID, first.ClaimToken, time.Now().UTC(), "stale failure", false); !errors.Is(err, webhooks.ErrClaimLost) {
		t.Fatalf("stale FailDelivery() error = %v, want ErrClaimLost", err)
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].Status != "delivering" || deliveries[0].Attempts != 2 {
		t.Fatalf("delivery after stale updates = %+v, error = %v, want current claim untouched", deliveries, err)
	}
	if err := store.CompleteDelivery(ctx, second.ID, second.ClaimToken); err != nil {
		t.Fatalf("current CompleteDelivery() error = %v", err)
	}
	deliveries, err = store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].Status != "succeeded" {
		t.Fatalf("delivery after current completion = %+v, error = %v", deliveries, err)
	}
}

func TestConcurrentWebhookWorkersCannotClaimSameDelivery(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)
	endpoint, _ := newLeaseTestDelivery(t, ctx, store, recordStore)

	type result struct {
		jobs []webhooks.DeliveryJob
		err  error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			jobs, err := store.ClaimDeliveries(ctx, 10, time.Minute)
			results <- result{jobs: jobs, err: err}
		}()
	}
	close(start)
	total := 0
	var claimed webhooks.DeliveryJob
	for i := 0; i < 2; i++ {
		got := <-results
		if got.err != nil {
			t.Fatalf("concurrent ClaimDeliveries() error = %v", got.err)
		}
		total += len(got.jobs)
		if len(got.jobs) == 1 {
			claimed = got.jobs[0]
		}
	}
	if total != 1 {
		t.Fatalf("concurrent claims = %d, want exactly one active claim", total)
	}
	if claimed.ClaimToken == "" {
		t.Fatal("claimed job token is empty")
	}
	if err := store.CompleteDelivery(ctx, claimed.ID, claimed.ClaimToken); err != nil {
		t.Fatalf("CompleteDelivery() error = %v", err)
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].Status != "succeeded" {
		t.Fatalf("delivery after concurrent claim = %+v, error = %v", deliveries, err)
	}
}

func TestWebhookRetryRemainsCorrectAfterClaimRecovery(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)
	endpoint, _ := newLeaseTestDelivery(t, ctx, store, recordStore)

	jobs, err := store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("first ClaimDeliveries() = %+v, error = %v, want one job", jobs, err)
	}
	first := jobs[0]
	if err := store.FailDelivery(ctx, first.ID, first.ClaimToken, time.Now().UTC().Add(-time.Second), "temporary failure", false); err != nil {
		t.Fatalf("FailDelivery(retry) error = %v", err)
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].Status != "pending" || deliveries[0].Attempts != 1 {
		t.Fatalf("delivery after retry = %+v, error = %v, want pending attempt 1", deliveries, err)
	}

	jobs, err = store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 1 || jobs[0].Attempts != 2 || jobs[0].ClaimToken == "" {
		t.Fatalf("retry ClaimDeliveries() = %+v, error = %v, want attempt 2", jobs, err)
	}
	if err := store.CompleteDelivery(ctx, jobs[0].ID, jobs[0].ClaimToken); err != nil {
		t.Fatalf("CompleteDelivery(retry) error = %v", err)
	}
	deliveries, err = store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].Status != "succeeded" {
		t.Fatalf("delivery after retry completion = %+v, error = %v", deliveries, err)
	}
}
