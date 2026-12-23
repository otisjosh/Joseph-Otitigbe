package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

func TestWebhookSecretRotationFailsQueuedDeliveriesAndUsesNewSecret(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Rotation",
		URL:        "https://example.test/hooks/rotation",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "old-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	if _, err := recordStore.Create(ctx, "Ada Lovelace", fmt.Sprintf("ada-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create record error = %v", err)
	}

	badActor := int64(999999999)
	if _, err := store.RotateEndpointSecret(ctx, endpoint.ID, "rolled-back-secret", &badActor); !errors.Is(err, webhooks.ErrUnavailable) {
		t.Fatalf("rotation with invalid audit actor error = %v, want ErrUnavailable", err)
	}
	var storedSecret string
	if err := pool.QueryRow(ctx, `SELECT secret FROM atlas_webhook_endpoints WHERE id = $1`, endpoint.ID).Scan(&storedSecret); err != nil {
		t.Fatalf("read secret after failed rotation: %v", err)
	}
	if storedSecret != "old-secret" {
		t.Fatal("stored secret changed after failed audit")
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].Status != "pending" {
		t.Fatalf("deliveries after failed audit = %+v, error = %v, want one pending delivery", deliveries, err)
	}

	rotated, err := store.RotateEndpointSecret(ctx, endpoint.ID, "new-secret", nil)
	if err != nil {
		t.Fatalf("RotateEndpointSecret() error = %v", err)
	}
	if rotated.ID != endpoint.ID || !rotated.Active || rotated.UpdatedAt.Before(endpoint.UpdatedAt) {
		t.Fatalf("rotated endpoint = %+v, want active endpoint %d", rotated, endpoint.ID)
	}
	if err := pool.QueryRow(ctx, `SELECT secret FROM atlas_webhook_endpoints WHERE id = $1`, endpoint.ID).Scan(&storedSecret); err != nil {
		t.Fatalf("read stored secret: %v", err)
	}
	if storedSecret != "new-secret" {
		t.Fatal("stored secret was not replaced")
	}

	deliveries, err = store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("ListDeliveries() = %+v, error = %v, want one delivery", deliveries, err)
	}
	if deliveries[0].Status != "failed" || deliveries[0].LastError == nil || *deliveries[0].LastError != "secret rotated" {
		t.Fatalf("delivery after rotation = %+v, want failed with secret rotated", deliveries[0])
	}
	if jobs, err := store.ClaimDeliveries(ctx, 10, time.Minute); err != nil || len(jobs) != 0 {
		t.Fatalf("ClaimDeliveries() after rotation = %+v, error = %v, want no jobs", jobs, err)
	}

	replayed, err := store.ReplayDelivery(ctx, endpoint.ID, deliveries[0].ID)
	if err != nil {
		t.Fatalf("ReplayDelivery() error = %v", err)
	}
	if replayed.Status != "pending" {
		t.Fatalf("replayed delivery = %+v, want pending", replayed)
	}
	jobs, err := store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("ClaimDeliveries() after replay = %+v, error = %v, want one job", jobs, err)
	}
	if jobs[0].Secret != "new-secret" {
		t.Fatal("claimed delivery did not use the replacement secret")
	}

	if _, err := recordStore.Create(ctx, "Grace Hopper", fmt.Sprintf("grace-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create second record error = %v", err)
	}
	if _, err := store.RotateEndpointSecret(ctx, endpoint.ID, "newer-secret", nil); err != nil {
		t.Fatalf("second RotateEndpointSecret() error = %v", err)
	}
	if err := store.CompleteDelivery(ctx, jobs[0].ID, jobs[0].ClaimToken); !errors.Is(err, webhooks.ErrClaimLost) {
		t.Fatalf("CompleteDelivery() after rotation error = %v, want ErrClaimLost", err)
	}
	deliveries, err = store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 2 {
		t.Fatalf("ListDeliveries() after second rotation = %+v, error = %v, want two deliveries", deliveries, err)
	}
	for _, delivery := range deliveries {
		if delivery.Status != "failed" || delivery.LastError == nil || *delivery.LastError != "secret rotated" {
			t.Fatalf("delivery after second rotation = %+v, want failed with secret rotated", delivery)
		}
	}

	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_audit_events
		WHERE action = 'webhook_endpoint.secret_rotated' AND resource_type = 'webhook_endpoint'
			AND resource_id = $1`, endpoint.ID).Scan(&auditCount); err != nil {
		t.Fatalf("count secret rotation audit events: %v", err)
	}
	if auditCount != 2 {
		t.Fatalf("secret rotation audit events = %d, want 2", auditCount)
	}
	var auditDetails string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(string_agg(details::text, ' '), '') FROM atlas_audit_events
		WHERE action = 'webhook_endpoint.secret_rotated' AND resource_id = $1`, endpoint.ID).Scan(&auditDetails); err != nil {
		t.Fatalf("read secret rotation audit details: %v", err)
	}
	if strings.Contains(auditDetails, "new-secret") || strings.Contains(auditDetails, "newer-secret") || strings.Contains(auditDetails, "rolled-back-secret") {
		t.Fatalf("secret rotation audit details leaked a secret: %s", auditDetails)
	}

	if _, err := store.RotateEndpointSecret(ctx, 999999999, "missing", nil); !errors.Is(err, webhooks.ErrNotFound) {
		t.Fatalf("missing endpoint rotation error = %v, want ErrNotFound", err)
	}
	if _, err := store.DeleteEndpoint(ctx, endpoint.ID, nil); err != nil {
		t.Fatalf("DeleteEndpoint() error = %v", err)
	}
	if _, err := store.RotateEndpointSecret(ctx, endpoint.ID, "inactive", nil); !errors.Is(err, webhooks.ErrEndpointInactive) {
		t.Fatalf("inactive endpoint rotation error = %v, want ErrEndpointInactive", err)
	}
}
