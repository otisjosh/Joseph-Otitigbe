package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

func TestWebhookEndpointUpdatePersistsFieldsAndAudits(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Original",
		URL:        "https://example.test/hooks/original",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "update-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	if endpoint.UpdatedAt.IsZero() {
		t.Fatal("created endpoint updated_at is zero")
	}
	if _, err := recordStore.Create(ctx, "Ada Lovelace", fmt.Sprintf("ada-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create record error = %v", err)
	}

	time.Sleep(2 * time.Millisecond)
	name := "Updated"
	newURL := "https://example.test/hooks/updated"
	eventTypes := []string{webhooks.EventRecordUpdated, webhooks.EventRecordDeleted}
	active := true
	updated, err := store.UpdateEndpoint(ctx, endpoint.ID, webhooks.EndpointUpdate{
		Name:       &name,
		URL:        &newURL,
		EventTypes: eventTypes,
		Active:     &active,
	}, nil)
	if err != nil {
		t.Fatalf("UpdateEndpoint() error = %v", err)
	}
	if updated.Name != name || updated.URL != newURL || !updated.Active {
		t.Fatalf("updated endpoint = %+v, want updated fields", updated)
	}
	if len(updated.EventTypes) != 2 || updated.EventTypes[0] != webhooks.EventRecordUpdated || updated.EventTypes[1] != webhooks.EventRecordDeleted {
		t.Fatalf("updated event types = %v, want record.updated and record.deleted", updated.EventTypes)
	}
	if !updated.UpdatedAt.After(endpoint.UpdatedAt) {
		t.Fatalf("updated_at = %s, want after %s", updated.UpdatedAt, endpoint.UpdatedAt)
	}

	var detailsJSON []byte
	if err := pool.QueryRow(ctx, `SELECT details FROM atlas_audit_events
		WHERE action = 'webhook_endpoint.updated' AND resource_type = 'webhook_endpoint' AND resource_id = $1
		ORDER BY id DESC LIMIT 1`, endpoint.ID).Scan(&detailsJSON); err != nil {
		t.Fatalf("read update audit details: %v", err)
	}
	var details map[string]string
	if err := json.Unmarshal(detailsJSON, &details); err != nil {
		t.Fatalf("decode update audit details: %v", err)
	}
	if details["name_changed"] != "true" || details["url_changed"] != "true" || details["active"] != "true" {
		t.Fatalf("update audit details = %v, want changed flags and active state", details)
	}
	if details["event_types"] != "record.updated,record.deleted" {
		t.Fatalf("update audit event_types = %q, want updated event types", details["event_types"])
	}

	jobs, err := store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("ClaimDeliveries() = %+v, error = %v, want one job", jobs, err)
	}
	if jobs[0].URL != newURL {
		t.Fatalf("claimed delivery URL = %q, want updated URL %q", jobs[0].URL, newURL)
	}
	if err := store.FailDelivery(ctx, jobs[0].ID, jobs[0].ClaimToken, time.Now().UTC(), "delivery failed", true); err != nil {
		t.Fatalf("FailDelivery() error = %v", err)
	}

	inactive := false
	updated, err = store.UpdateEndpoint(ctx, endpoint.ID, webhooks.EndpointUpdate{Active: &inactive}, nil)
	if err != nil {
		t.Fatalf("UpdateEndpoint(deactivate) error = %v", err)
	}
	if updated.Active {
		t.Fatalf("deactivated endpoint = %+v, want inactive", updated)
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("ListDeliveries() = %+v, error = %v, want one delivery", deliveries, err)
	}
	if deliveries[0].Status != "failed" {
		t.Fatalf("delivery status after deactivation = %q, want failed", deliveries[0].Status)
	}

	active = true
	updated, err = store.UpdateEndpoint(ctx, endpoint.ID, webhooks.EndpointUpdate{Active: &active}, nil)
	if err != nil {
		t.Fatalf("UpdateEndpoint(reactivate) error = %v", err)
	}
	if !updated.Active {
		t.Fatalf("reactivated endpoint = %+v, want active", updated)
	}
	replayed, err := store.ReplayDelivery(ctx, endpoint.ID, deliveries[0].ID)
	if err != nil {
		t.Fatalf("ReplayDelivery() after reactivation error = %v", err)
	}
	if replayed.Status != "pending" || replayed.Attempts != 0 {
		t.Fatalf("replayed delivery = %+v, want pending reset delivery", replayed)
	}

	var updateAuditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_audit_events
		WHERE action = 'webhook_endpoint.updated' AND resource_type = 'webhook_endpoint' AND resource_id = $1`, endpoint.ID).Scan(&updateAuditCount); err != nil {
		t.Fatalf("count update audit events: %v", err)
	}
	if updateAuditCount != 3 {
		t.Fatalf("update audit events = %d, want 3", updateAuditCount)
	}

	if _, err := store.UpdateEndpoint(ctx, 999999999, webhooks.EndpointUpdate{Name: &name}, nil); !errors.Is(err, webhooks.ErrNotFound) {
		t.Fatalf("missing endpoint update error = %v, want ErrNotFound", err)
	}
}
