package postgres

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/otisjosh/Joseph-Otitigbe/internal/audit"
)

type AuditStore struct{ pool *pgxpool.Pool }

func NewAuditStore(pool *pgxpool.Pool) *AuditStore { return &AuditStore{pool: pool} }

type auditExecutor interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func insertAuditEvent(ctx context.Context, exec auditExecutor, event audit.Event) error {
	details := event.Details
	if details == nil {
		details = map[string]string{}
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("encode audit event details: %w", err)
	}
	var requestID, outcome any
	if event.RequestID != "" {
		requestID = event.RequestID
	}
	if event.Outcome != "" {
		outcome = event.Outcome
	}
	_, err = exec.Exec(ctx, `INSERT INTO atlas_audit_events
(actor_key_id, action, resource_type, resource_id, details, request_id, outcome)
VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		event.ActorKeyID, event.Action, event.ResourceType, event.ResourceID, encoded, requestID, outcome)
	return err
}

// RecordAuthentication persists one sampled authentication outcome. Client
// identities are used only for sampling and are never passed to or stored by
// this method.
func (s *AuditStore) RecordAuthentication(ctx context.Context, outcome, reason, requestID string, actorKeyID *int64) error {
	details := map[string]string{}
	if reason != "" {
		details["reason"] = reason
	}
	var resourceID *int64
	if outcome == audit.OutcomeSuccess && actorKeyID != nil {
		resourceID = actorKeyID
	}
	return insertAuditEvent(ctx, s.pool, audit.Event{
		ActorKeyID:   actorKeyID,
		Action:       audit.ActionAuthenticationAttempt,
		ResourceType: audit.ResourceTypeAuthentication,
		ResourceID:   resourceID,
		Details:      details,
		RequestID:    requestID,
		Outcome:      outcome,
	})
}

func (s *AuditStore) ListEvents(ctx context.Context, limit int, beforeID int64) ([]audit.Event, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, occurred_at, actor_key_id, action, resource_type, resource_id, details, request_id, outcome
FROM atlas_audit_events
WHERE ($1::bigint = 0 OR id < $1)
ORDER BY id DESC LIMIT $2`, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]audit.Event, 0)
	for rows.Next() {
		var event audit.Event
		var actorID, resourceID pgtype.Int8
		var requestID, outcome pgtype.Text
		var details []byte
		if err := rows.Scan(&event.ID, &event.OccurredAt, &actorID, &event.Action, &event.ResourceType, &resourceID, &details, &requestID, &outcome); err != nil {
			return nil, err
		}
		if actorID.Valid {
			event.ActorKeyID = &actorID.Int64
		}
		if resourceID.Valid {
			event.ResourceID = &resourceID.Int64
		}
		if requestID.Valid {
			event.RequestID = requestID.String
		}
		if outcome.Valid {
			event.Outcome = outcome.String
		}
		if err := json.Unmarshal(details, &event.Details); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}
