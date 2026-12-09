package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/otisjosh/Joseph-Otitigbe/internal/records"
	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

func TestRecordMutationsPersistAuditAndWebhookEvents(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewStore(pool)
	webhookStore := NewWebhookStore(pool)

	other, err := store.Create(ctx, "Grace Hopper", fmt.Sprintf("grace-%d@example.test", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("Create(other) error = %v", err)
	}
	endpoint, err := webhookStore.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Record lifecycle",
		URL:        "https://example.test/hooks/records",
		EventTypes: []string{webhooks.EventRecordCreated, webhooks.EventRecordUpdated, webhooks.EventRecordDeleted},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}

	created, err := store.Create(ctx, "Ada Lovelace", fmt.Sprintf("ada-%d@example.test", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if created.UpdatedAt.IsZero() {
		t.Fatal("created record updated_at is zero")
	}

	name := "Ada Byron"
	updated, err := store.Update(ctx, created.ID, records.UpdateInput{Name: &name})
	if err != nil {
		t.Fatalf("Update(name) error = %v", err)
	}
	if updated.Name != name || updated.Email != created.Email || updated.UpdatedAt.Before(created.UpdatedAt) {
		t.Fatalf("updated record = %+v, want new name, unchanged email, and non-decreasing updated_at", updated)
	}
	if _, err := store.Update(ctx, created.ID, records.UpdateInput{Email: &other.Email}); !errors.Is(err, records.ErrDuplicate) {
		t.Fatalf("duplicate email error = %v, want records.ErrDuplicate", err)
	}
	email := fmt.Sprintf("ada.byron-%d@example.test", time.Now().UnixNano())
	updated, err = store.Update(ctx, created.ID, records.UpdateInput{Email: &email})
	if err != nil || updated.Email != email || updated.Name != name {
		t.Fatalf("Update(email) = %+v, error = %v, want new email and preserved name", updated, err)
	}

	deleted, err := store.Delete(ctx, created.ID)
	if err != nil || deleted.ID != created.ID || deleted.Email != email {
		t.Fatalf("Delete() = %+v, error = %v, want deleted record", deleted, err)
	}
	if _, err := store.Get(ctx, created.ID); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("Get() after delete error = %v, want records.ErrNotFound", err)
	}

	deliveries, err := webhookStore.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() error = %v", err)
	}
	wantTypes := []string{webhooks.EventRecordDeleted, webhooks.EventRecordUpdated, webhooks.EventRecordUpdated, webhooks.EventRecordCreated}
	if len(deliveries) != len(wantTypes) {
		t.Fatalf("deliveries = %+v, want %d", deliveries, len(wantTypes))
	}
	for i, want := range wantTypes {
		if deliveries[i].EventType != want || deliveries[i].Status != "pending" {
			t.Fatalf("delivery %d = %+v, want pending %s", i, deliveries[i], want)
		}
	}

	rows, err := pool.Query(ctx, `SELECT action, details->>'fields'
		FROM atlas_audit_events
		WHERE resource_type = 'record' AND resource_id = $1
		ORDER BY id`, created.ID)
	if err != nil {
		t.Fatalf("query audit events: %v", err)
	}
	defer rows.Close()
	type auditRow struct{ action, fields string }
	var auditRows []auditRow
	for rows.Next() {
		var row auditRow
		var fields pgtype.Text
		if err := rows.Scan(&row.action, &fields); err != nil {
			t.Fatalf("scan audit event: %v", err)
		}
		if fields.Valid {
			row.fields = fields.String
		}
		auditRows = append(auditRows, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate audit events: %v", err)
	}
	wantAudit := []auditRow{
		{action: "record.created"},
		{action: "record.updated", fields: "name"},
		{action: "record.updated", fields: "email"},
		{action: "record.deleted"},
	}
	if len(auditRows) != len(wantAudit) {
		t.Fatalf("audit rows = %+v, want %+v", auditRows, wantAudit)
	}
	for i, want := range wantAudit {
		if auditRows[i] != want {
			t.Fatalf("audit row %d = %+v, want %+v", i, auditRows[i], want)
		}
	}
}

func TestRecordMutationsOnlyEnqueueSubscribedEvents(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewStore(pool)
	webhookStore := NewWebhookStore(pool)

	endpoint, err := webhookStore.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Created only",
		URL:        "https://example.test/hooks/created",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	record, err := store.Create(ctx, "Ada Lovelace", fmt.Sprintf("ada-%d@example.test", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	name := "Ada Byron"
	if _, err := store.Update(ctx, record.ID, records.UpdateInput{Name: &name}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if _, err := store.Delete(ctx, record.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	deliveries, err := webhookStore.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() error = %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].EventType != webhooks.EventRecordCreated {
		t.Fatalf("deliveries = %+v, want one record.created delivery", deliveries)
	}
}
