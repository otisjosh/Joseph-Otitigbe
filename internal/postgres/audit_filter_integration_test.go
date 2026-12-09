package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/audit"
	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
)

func TestAuditEventFilters(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	manager := auth.NewKeyManager(NewKeyStore(pool))
	admin, _, err := manager.Create(ctx, "audit-filter-admin", auth.RoleAdmin, nil)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM atlas_audit_events"); err != nil {
		t.Fatalf("clear bootstrap audit events: %v", err)
	}

	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	insert := func(occurredAt time.Time, actor *int64, action, resourceType, outcome string) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO atlas_audit_events
			(occurred_at, actor_key_id, action, resource_type, details, outcome)
			VALUES ($1, $2, $3, $4, '{}'::jsonb, $5) RETURNING id`,
			occurredAt, actor, action, resourceType, outcome).Scan(&id); err != nil {
			t.Fatalf("insert audit event: %v", err)
		}
		return id
	}
	recordEventID := insert(base, &admin.ID, "record.created", audit.ResourceTypeRecord, audit.OutcomeSuccess)
	apiKeyEventID := insert(base.Add(time.Minute), &admin.ID, "api_key.created", audit.ResourceTypeAPIKey, audit.OutcomeSuccess)
	authEventID := insert(base.Add(2*time.Minute), nil, audit.ActionAuthenticationAttempt, audit.ResourceTypeAuthentication, audit.OutcomeFailure)
	webhookEventID := insert(base.Add(3*time.Minute), &admin.ID, "webhook_endpoint.created", audit.ResourceTypeWebhookEndpoint, audit.OutcomeSuccess)

	store := NewAuditStore(pool)
	assertIDs := func(name string, options audit.ListOptions, want ...int64) {
		t.Helper()
		events, err := store.ListEvents(ctx, options)
		if err != nil {
			t.Fatalf("%s ListEvents() error = %v", name, err)
		}
		got := make([]int64, 0, len(events))
		for _, event := range events {
			got = append(got, event.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s IDs = %v, want %v", name, got, want)
		}
	}

	assertIDs("action", audit.ListOptions{Action: "record.created"}, recordEventID)
	assertIDs("resource type", audit.ListOptions{ResourceType: audit.ResourceTypeAPIKey}, apiKeyEventID)
	assertIDs("actor", audit.ListOptions{ActorKeyID: &admin.ID}, webhookEventID, apiKeyEventID, recordEventID)
	assertIDs("outcome", audit.ListOptions{Outcome: audit.OutcomeFailure}, authEventID)
	since := base.Add(time.Minute)
	until := base.Add(2 * time.Minute)
	assertIDs("time range", audit.ListOptions{Since: &since, Until: &until}, authEventID, apiKeyEventID)
	assertIDs("combined", audit.ListOptions{Action: "api_key.created", ActorKeyID: &admin.ID, Outcome: audit.OutcomeSuccess}, apiKeyEventID)
	assertIDs("before cursor", audit.ListOptions{BeforeID: authEventID, Limit: 10}, apiKeyEventID, recordEventID)
	assertIDs("limit", audit.ListOptions{Limit: 2}, webhookEventID, authEventID)
	assertIDs("no filters", audit.ListOptions{}, webhookEventID, authEventID, apiKeyEventID, recordEventID)
}
