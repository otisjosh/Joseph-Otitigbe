-- Direct database setup is required for this one fixture because Atlas intentionally
-- rejects loopback and private webhook destinations in ValidatePublicURL. A local
-- httptest receiver cannot be registered through the public API, and bypassing that
-- security control in the application would make the test environment unsafe.
--
-- Actual signed delivery is covered by the Go integration test
-- TestWebhookWorkerDeliversRecordCreatedEndToEnd, which uses a local httptest receiver
-- at the store/worker boundary. This fixture gives the dashboard a deterministic failed
-- delivery to inspect and replay without sending record data to an external service.
--
-- The fixture uses only existing columns/tables and is safe to rerun. It is applied only
-- to the disposable Compose database used by the E2E job.
DELETE FROM atlas_webhook_endpoints WHERE name = 'e2e-replay-fixture';

WITH endpoint AS (
    INSERT INTO atlas_webhook_endpoints (name, url, secret, event_types, active)
    VALUES (
        'e2e-replay-fixture',
        'http://127.0.0.1:9/hooks',
        'fixture-not-a-real-secret-00000000000000000',
        ARRAY['e2e.manual']::text[],
        true
    )
    RETURNING id
)
INSERT INTO atlas_webhook_deliveries (
    endpoint_id,
    event_id,
    event_type,
    payload,
    status,
    attempts,
    next_attempt_at,
    last_error
)
SELECT
    id,
    'e2e-replay-event',
    'e2e.manual',
    $json${"id":"e2e-fixture","type":"e2e.manual","data":{"id":0,"name":"fixture","email":"fixture@example.test"}}$json$::jsonb,
    'failed',
    1,
    now() + interval '1 day',
    'fixture failure'
FROM endpoint;
