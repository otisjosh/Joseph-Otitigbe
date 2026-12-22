package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/otisjosh/Joseph-Otitigbe/internal/records"
)

func (s *Store) CreateWithIdempotency(ctx context.Context, name, email string, key records.IdempotencyKey) (records.IdempotentResult, error) {
	return s.createWithIdempotency(ctx, []records.RecordInput{{Name: name, Email: email}}, key, true)
}

func (s *Store) BulkCreateWithIdempotency(ctx context.Context, inputs []records.RecordInput, key records.IdempotencyKey) (records.IdempotentResult, error) {
	return s.createWithIdempotency(ctx, inputs, key, false)
}

func (s *Store) createWithIdempotency(ctx context.Context, inputs []records.RecordInput, key records.IdempotencyKey, single bool) (records.IdempotentResult, error) {
	if err := records.ValidateIdempotencyKey(key.Key); err != nil {
		return records.IdempotentResult{}, err
	}
	normalized, err := normalizeRecordInputs(inputs)
	if err != nil {
		return records.IdempotentResult{}, err
	}
	fingerprint := records.IdempotencyFingerprint(key.Operation, normalized)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return records.IdempotentResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var acquired bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, idempotencyLockKey(key)).Scan(&acquired); err != nil {
		return records.IdempotentResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	if !acquired {
		return records.IdempotentResult{}, records.ErrIdempotencyInProgress
	}

	if _, err := tx.Exec(ctx, `DELETE FROM atlas_idempotency_keys
		WHERE actor_key_id = $1 AND operation = $2 AND idempotency_key = $3
			AND expires_at IS NOT NULL AND expires_at <= now()`,
		key.ActorKeyID, key.Operation, key.Key); err != nil {
		return records.IdempotentResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}

	var storedFingerprint []byte
	var status string
	var responseStatus pgtype.Int4
	var responseBody []byte
	err = tx.QueryRow(ctx, `SELECT request_fingerprint, status, response_status, response_body
		FROM atlas_idempotency_keys
		WHERE actor_key_id = $1 AND operation = $2 AND idempotency_key = $3
		FOR UPDATE`, key.ActorKeyID, key.Operation, key.Key).
		Scan(&storedFingerprint, &status, &responseStatus, &responseBody)
	switch {
	case err == nil:
		if !bytes.Equal(storedFingerprint, fingerprint[:]) {
			return records.IdempotentResult{}, records.ErrIdempotencyConflict
		}
		if status == "completed" {
			if !responseStatus.Valid || len(responseBody) == 0 {
				return records.IdempotentResult{}, fmt.Errorf("%w: completed idempotency entry has no response", records.ErrUnavailable)
			}
			return records.IdempotentResult{
				Status:   int(responseStatus.Int32),
				Body:     responseBody,
				Replayed: true,
			}, nil
		}
		return records.IdempotentResult{}, records.ErrIdempotencyInProgress
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return records.IdempotentResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}

	if _, err := tx.Exec(ctx, `INSERT INTO atlas_idempotency_keys
		(actor_key_id, operation, idempotency_key, request_fingerprint, status)
		VALUES ($1, $2, $3, $4, 'processing')`,
		key.ActorKeyID, key.Operation, key.Key, fingerprint[:]); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return records.IdempotentResult{}, records.ErrIdempotencyInProgress
		}
		return records.IdempotentResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}

	created, err := insertRecords(ctx, tx, normalized)
	if err != nil {
		return records.IdempotentResult{}, err
	}
	body, err := records.EncodeIdempotentResponse(created, single)
	if err != nil {
		return records.IdempotentResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	tag, err := tx.Exec(ctx, `UPDATE atlas_idempotency_keys
		SET status = 'completed', response_status = $4, response_body = $5,
			completed_at = now(), expires_at = now() + make_interval(secs => $6)
		WHERE actor_key_id = $1 AND operation = $2 AND idempotency_key = $3`,
		key.ActorKeyID, key.Operation, key.Key, http.StatusCreated, string(body), records.IdempotencyRetention.Seconds())
	if err != nil {
		return records.IdempotentResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	if tag.RowsAffected() != 1 {
		return records.IdempotentResult{}, fmt.Errorf("%w: idempotency entry was not completed", records.ErrUnavailable)
	}
	if err := tx.Commit(ctx); err != nil {
		return records.IdempotentResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	return records.IdempotentResult{Status: http.StatusCreated, Body: body}, nil
}

func idempotencyLockKey(key records.IdempotencyKey) int64 {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", key.ActorKeyID, key.Operation, key.Key)))
	return int64(binary.BigEndian.Uint64(sum[:8]))
}
