package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

func TestWebhookDeliveryReplayResetsFailedAndSucceededDeliveries(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Replay",
		URL:        "https://example.test/hooks/replay",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	if _, err := recordStore.Create(ctx, "Ada Lovelace", fmt.Sprintf("ada-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create record error = %v", err)
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("ListDeliveries() = %+v, error = %v, want one delivery", deliveries, err)
	}
	delivery := deliveries[0]
	if delivery.Status != "pending" {
		t.Fatalf("delivery status = %q, want pending", delivery.Status)
	}
	if _, err := store.ReplayDelivery(ctx, endpoint.ID, delivery.ID); !errors.Is(err, webhooks.ErrDeliveryNotReplayable) {
		t.Fatalf("replay pending error = %v, want ErrDeliveryNotReplayable", err)
	}

	jobs, err := store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("ClaimDeliveries() = %+v, error = %v, want one job", jobs, err)
	}
	if _, err := store.ReplayDelivery(ctx, endpoint.ID, delivery.ID); !errors.Is(err, webhooks.ErrDeliveryNotReplayable) {
		t.Fatalf("replay delivering error = %v, want ErrDeliveryNotReplayable", err)
	}
	if err := store.FailDelivery(ctx, jobs[0].ID, jobs[0].ClaimToken, time.Now().UTC(), "delivery failed", true); err != nil {
		t.Fatalf("FailDelivery() error = %v", err)
	}

	replayed, err := store.ReplayDelivery(ctx, endpoint.ID, delivery.ID)
	if err != nil {
		t.Fatalf("ReplayDelivery(failed) error = %v", err)
	}
	if replayed.Status != "pending" || replayed.Attempts != 0 || replayed.LastError != nil || replayed.DeliveredAt != nil || replayed.EventID != delivery.EventID {
		t.Fatalf("replayed delivery = %+v, want pending reset delivery", replayed)
	}

	jobs, err = store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 1 || jobs[0].ID != delivery.ID || jobs[0].Attempts != 1 {
		t.Fatalf("ClaimDeliveries() after replay = %+v, error = %v, want one first-attempt job", jobs, err)
	}
	if err := store.CompleteDelivery(ctx, jobs[0].ID, jobs[0].ClaimToken); err != nil {
		t.Fatalf("CompleteDelivery() error = %v", err)
	}
	replayed, err = store.ReplayDelivery(ctx, endpoint.ID, delivery.ID)
	if err != nil {
		t.Fatalf("ReplayDelivery(succeeded) error = %v", err)
	}
	if replayed.Status != "pending" || replayed.Attempts != 0 {
		t.Fatalf("replayed delivery = %+v, want pending reset delivery", replayed)
	}

	other, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Other",
		URL:        "https://example.test/hooks/other",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "other-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint(other) error = %v", err)
	}
	if _, err := store.ReplayDelivery(ctx, other.ID, delivery.ID); !errors.Is(err, webhooks.ErrDeliveryNotFound) {
		t.Fatalf("wrong endpoint replay error = %v, want ErrDeliveryNotFound", err)
	}
	if _, err := store.ReplayDelivery(ctx, 999999999, delivery.ID); !errors.Is(err, webhooks.ErrNotFound) {
		t.Fatalf("missing endpoint replay error = %v, want ErrNotFound", err)
	}

	if _, err := store.DeleteEndpoint(ctx, endpoint.ID, nil); err != nil {
		t.Fatalf("DeleteEndpoint() error = %v", err)
	}
	if _, err := store.ReplayDelivery(ctx, endpoint.ID, delivery.ID); !errors.Is(err, webhooks.ErrEndpointInactive) {
		t.Fatalf("inactive endpoint replay error = %v, want ErrEndpointInactive", err)
	}

	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_audit_events
		WHERE action = 'webhook_delivery.replayed' AND resource_type = 'webhook_endpoint'
			AND resource_id = $1 AND details->>'delivery_id' = $2`, endpoint.ID, fmt.Sprintf("%d", delivery.ID)).Scan(&auditCount); err != nil {
		t.Fatalf("count replay audit events: %v", err)
	}
	if auditCount != 2 {
		t.Fatalf("replay audit events = %d, want 2", auditCount)
	}
}
