package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/records"
	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

func TestBulkCreateRecordsIsAtomicAndEmitsEvents(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewStore(pool)
	webhookStore := NewWebhookStore(pool)

	endpoint, err := webhookStore.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Bulk records",
		URL:        "https://example.test/hooks/bulk",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "bulk-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}

	created, err := store.BulkCreate(ctx, []records.RecordInput{
		{Name: " Ada Lovelace ", Email: " ada@example.test "},
		{Name: "Grace Hopper", Email: "grace@example.test"},
	})
	if err != nil {
		t.Fatalf("BulkCreate() error = %v", err)
	}
	if len(created) != 2 || created[0].ID >= created[1].ID || created[0].Name != "Ada Lovelace" || created[0].Email != "ada@example.test" {
		t.Fatalf("BulkCreate() = %+v, want two normalized records with increasing IDs", created)
	}

	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_audit_events
		WHERE action = 'record.created' AND resource_id = ANY($1)`, []int64{created[0].ID, created[1].ID}).Scan(&auditCount); err != nil {
		t.Fatalf("count record.created audit events: %v", err)
	}
	if auditCount != 2 {
		t.Fatalf("record.created audit events = %d, want 2", auditCount)
	}
	deliveries, err := webhookStore.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 2 {
		t.Fatalf("ListDeliveries() = %+v, error = %v, want two deliveries", deliveries, err)
	}

	if _, err := store.BulkCreate(ctx, []records.RecordInput{
		{Name: "Alan Turing", Email: "alan@example.test"},
		{Name: "Duplicate", Email: "ADA@example.test"},
	}); !errors.Is(err, records.ErrDuplicate) {
		t.Fatalf("existing duplicate batch error = %v, want ErrDuplicate", err)
	}
	if _, err := store.BulkCreate(ctx, []records.RecordInput{
		{Name: "First", Email: "first@example.test"},
		{Name: "Second", Email: "FIRST@example.test"},
	}); !errors.Is(err, records.ErrDuplicate) {
		t.Fatalf("in-batch duplicate error = %v, want ErrDuplicate", err)
	}
	var recordCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_records`).Scan(&recordCount); err != nil {
		t.Fatalf("count records: %v", err)
	}
	if recordCount != 2 {
		t.Fatalf("record count after failed batches = %d, want 2", recordCount)
	}
	deliveries, err = webhookStore.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 2 {
		t.Fatalf("deliveries after failed batches = %+v, error = %v, want two", deliveries, err)
	}

	if _, err := store.BulkCreate(ctx, []records.RecordInput{{Name: "Bad", Email: "not-an-email"}}); !errors.Is(err, records.ErrInvalidRecord) {
		t.Fatalf("invalid batch error = %v, want ErrInvalidRecord", err)
	}
	if _, err := store.BulkCreate(ctx, nil); !errors.Is(err, records.ErrInvalidRecord) {
		t.Fatalf("empty batch error = %v, want ErrInvalidRecord", err)
	}
}
