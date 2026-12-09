package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

func TestWebhookStoreEnqueuesClaimsCompletesAndFailsDeliveries(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Billing",
		URL:        "https://example.test/hooks/billing",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	if endpoint.ID < 1 || !endpoint.Active {
		t.Fatalf("endpoint = %+v, want an active endpoint", endpoint)
	}

	record, err := recordStore.Create(ctx, "Ada Lovelace", fmt.Sprintf("ada-%d@example.test", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("Create record error = %v", err)
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() error = %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].Status != "pending" || deliveries[0].EventType != webhooks.EventRecordCreated || deliveries[0].EventID == "" {
		t.Fatalf("deliveries = %+v, want one pending record.created delivery", deliveries)
	}

	jobs, err := store.ClaimDeliveries(ctx, 10)
	if err != nil {
		t.Fatalf("ClaimDeliveries() error = %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("claimed jobs = %+v, want one", jobs)
	}
	job := jobs[0]
	if job.URL != endpoint.URL || job.Secret != "test-secret" || job.Attempts != 1 || job.Status != "delivering" {
		t.Fatalf("job = %+v, want endpoint details and first attempt", job)
	}
	var event struct {
		Type string `json:"type"`
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(job.Payload, &event); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if event.Type != webhooks.EventRecordCreated || event.Data.ID != record.ID {
		t.Fatalf("payload = %+v, want record %d", event, record.ID)
	}
	if err := store.CompleteDelivery(ctx, job.ID); err != nil {
		t.Fatalf("CompleteDelivery() error = %v", err)
	}
	deliveries, err = store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() after completion error = %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].Status != "succeeded" || deliveries[0].DeliveredAt == nil {
		t.Fatalf("deliveries after completion = %+v, want one succeeded delivery", deliveries)
	}

	if _, err := recordStore.Create(ctx, "Grace Hopper", fmt.Sprintf("grace-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create second record error = %v", err)
	}
	jobs, err = store.ClaimDeliveries(ctx, 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("second ClaimDeliveries() = %+v, error = %v, want one", jobs, err)
	}
	next := time.Now().UTC().Add(time.Minute)
	if err := store.FailDelivery(ctx, jobs[0].ID, next, "temporary failure", false); err != nil {
		t.Fatalf("FailDelivery(retry) error = %v", err)
	}
	deliveries, err = store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() after retry error = %v", err)
	}
	if deliveries[0].Status != "pending" || deliveries[0].Attempts != 1 || deliveries[0].LastError == nil || *deliveries[0].LastError != "temporary failure" {
		t.Fatalf("delivery after retry = %+v, want pending with a retry error", deliveries[0])
	}

	if _, err := recordStore.Create(ctx, "Katherine Johnson", fmt.Sprintf("katherine-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create third record error = %v", err)
	}
	jobs, err = store.ClaimDeliveries(ctx, 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("third ClaimDeliveries() = %+v, error = %v, want one", jobs, err)
	}
	if err := store.FailDelivery(ctx, jobs[0].ID, time.Now().UTC(), "permanent failure", true); err != nil {
		t.Fatalf("FailDelivery(final) error = %v", err)
	}
	deliveries, err = store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() after final failure error = %v", err)
	}
	if deliveries[0].Status != "failed" || deliveries[0].LastError == nil || *deliveries[0].LastError != "permanent failure" {
		t.Fatalf("delivery after final failure = %+v, want failed", deliveries[0])
	}
}

func TestWebhookStoreDeactivationDisablesPendingDeliveries(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Disabled",
		URL:        "https://example.test/hooks/disabled",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	if _, err := recordStore.Create(ctx, "Pending", fmt.Sprintf("pending-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create record error = %v", err)
	}
	disabled, err := store.DeleteEndpoint(ctx, endpoint.ID, nil)
	if err != nil {
		t.Fatalf("DeleteEndpoint() error = %v", err)
	}
	if disabled.Active {
		t.Fatalf("deleted endpoint = %+v, want inactive", disabled)
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() error = %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].Status != "failed" || deliveries[0].LastError == nil || *deliveries[0].LastError != "endpoint disabled" {
		t.Fatalf("deliveries = %+v, want one failed delivery", deliveries)
	}
	jobs, err := store.ClaimDeliveries(ctx, 10)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("ClaimDeliveries() = %+v, error = %v, want none", jobs, err)
	}
	if _, err := store.DeleteEndpoint(ctx, endpoint.ID, nil); !errors.Is(err, webhooks.ErrNotFound) {
		t.Fatalf("second DeleteEndpoint() error = %v, want ErrNotFound", err)
	}
}

func TestWebhookStorePersistsMetadataAndAuditEvents(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Audit",
		URL:        "https://example.test/hooks/audit",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	endpoints, err := store.ListEndpoints(ctx)
	if err != nil {
		t.Fatalf("ListEndpoints() error = %v", err)
	}
	if len(endpoints) != 1 || endpoints[0].ID != endpoint.ID || endpoints[0].Name != "Audit" {
		t.Fatalf("endpoints = %+v, want the created endpoint", endpoints)
	}
	loaded, err := store.GetEndpoint(ctx, endpoint.ID)
	if err != nil || loaded.ID != endpoint.ID {
		t.Fatalf("GetEndpoint() = %+v, error = %v", loaded, err)
	}
	if _, err := store.GetEndpoint(ctx, endpoint.ID+100); !errors.Is(err, webhooks.ErrNotFound) {
		t.Fatalf("GetEndpoint(missing) error = %v, want ErrNotFound", err)
	}
	if _, err := store.ListDeliveries(ctx, endpoint.ID+100, 10); !errors.Is(err, webhooks.ErrNotFound) {
		t.Fatalf("ListDeliveries(missing) error = %v, want ErrNotFound", err)
	}

	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_audit_events WHERE resource_type = 'webhook_endpoint' AND action = 'webhook_endpoint.created'`).Scan(&auditCount); err != nil {
		t.Fatalf("count webhook audit events: %v", err)
	}
	if auditCount != 1 {
		t.Fatalf("webhook audit event count = %d, want 1", auditCount)
	}
}

func TestWebhookWorkerDeliversRecordCreatedEndToEnd(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)

	received := make(chan struct{}, 1)
	var signature, timestamp string
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signature = r.Header.Get(webhooks.HeaderSignature)
		timestamp = r.Header.Get(webhooks.HeaderTimestamp)
		body, _ = io.ReadAll(r.Body)
		received <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "End to end",
		URL:        server.URL,
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "e2e-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	record, err := recordStore.Create(ctx, "End To End", fmt.Sprintf("e2e-%d@example.test", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("Create record error = %v", err)
	}

	worker := webhooks.NewWorker(store, slog.New(slog.NewTextHandler(io.Discard, nil)), server.Client())
	workerCtx, stopWorker := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(workerCtx)
	}()
	defer func() {
		stopWorker()
		<-done
	}()

	select {
	case <-received:
	case <-ctx.Done():
		t.Fatal("timed out waiting for webhook delivery")
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
		if err == nil && len(deliveries) == 1 && deliveries[0].Status == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivery did not succeed: deliveries=%+v error=%v", deliveries, err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	unixTimestamp, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		t.Fatalf("timestamp header = %q, want Unix seconds", timestamp)
	}
	if signature != webhooks.Sign("e2e-secret", time.Unix(unixTimestamp, 0).UTC(), body) {
		t.Fatalf("signature header = %q, want a valid HMAC", signature)
	}
	var event struct {
		Type string `json:"type"`
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &event); err != nil {
		t.Fatalf("decode delivered body: %v", err)
	}
	if event.Type != webhooks.EventRecordCreated || event.Data.ID != record.ID {
		t.Fatalf("delivered event = %+v, want record %d", event, record.ID)
	}
}
