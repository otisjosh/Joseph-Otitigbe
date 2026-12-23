# Atlas API

The authoritative machine-readable contract is [OpenAPI 3.1](openapi.yaml). All error responses from documented application endpoints use:

```json
{"error":{"code":"permission_denied","message":"the API key does not have permission for this operation"}}
```

Atlas also serves a browser admin dashboard at `/admin/`. It is a static SPA that calls the same API with an administrator bearer key; it does not add API routes, cookies, or a separate server-side session. See the [deployment guide](DEPLOYMENT.md#admin-dashboard) for credential handling and hosting details.

## Authentication

`GET /healthz` and `GET /readyz` are public and do not require an API key. All other documented endpoints require a bearer key:

```http
Authorization: Bearer ${ATLAS_API_KEY}
```

For example, set `ATLAS_API_KEY` from a secure secret store and `ATLAS_BASE_URL` to the service address:

```sh
curl -i -H "Authorization: Bearer ${ATLAS_API_KEY}" \
  "${ATLAS_BASE_URL}/records/42"
```

Reader keys can retrieve records; writer keys can retrieve, create, update, and delete records; admin keys can manage API keys, role assignments, and audit logs. Roles and permissions are predefined.

## Request IDs

Every response from Atlas includes a fresh `X-Request-ID` response header containing 32 lowercase hexadecimal characters. Atlas generates the ID and replaces any caller-supplied value. Use the response ID when reporting an issue. Structured request logs include the ID with method, route template, status, and duration.

## Public operational endpoints

- `GET /healthz` is a lightweight liveness probe. It does not query PostgreSQL. Success is `200 OK` with an empty body.
- `GET /readyz` pings PostgreSQL using a two-second context timeout. Success is `200 OK` with `{"status":"ready"}`; failure is `503 Service Unavailable` with a generic JSON error that contains no connection details.

```sh
curl -i "${ATLAS_BASE_URL}/healthz"
curl -i "${ATLAS_BASE_URL}/readyz"
```

## Records

Create a record with `POST /records` (requires `records:write`):

```sh
curl -i -X POST "${ATLAS_BASE_URL}/records" \
  -H "Authorization: Bearer ${ATLAS_API_KEY}" \
  -H "Content-Type: application/json" \
  --data '{"name":"Ada Lovelace","email":"ada@example.com"}'
```

Request body:

```json
{"name":"Ada Lovelace","email":"ada@example.com"}
```

A successful response is `201 Created`:

```json
{"id":42,"name":"Ada Lovelace","email":"ada@example.com","created_at":"2026-01-01T12:00:00Z","updated_at":"2026-01-01T12:00:00Z"}
```

Create up to 100 records atomically with `POST /records/bulk` (requires `records:write`):

```sh
curl -i -X POST "${ATLAS_BASE_URL}/records/bulk" \
  -H "Authorization: Bearer ${ATLAS_API_KEY}" \
  -H "Content-Type: application/json" \
  --data '{"records":[{"name":"Ada Lovelace","email":"ada@example.com"},{"name":"Grace Hopper","email":"grace@example.com"}]}'
```

The response is `201 Created` with a `records` array in request order. The batch is all-or-nothing: an invalid field, an email repeated within the batch, or an email that already exists returns `400 invalid_record` or `409 duplicate_record` and creates nothing. Each record still gets its own `record.created` audit event and webhook event. A batch must contain 1–100 records, and the request body is limited to 1 MiB.

### Idempotent record creation

`POST /records` and `POST /records/bulk` accept an optional `Idempotency-Key` request header. Use a new key for each logical create operation and reuse the same key when retrying that operation:

```sh
curl -i -X POST "${ATLAS_BASE_URL}/records" \
  -H "Authorization: Bearer ${ATLAS_API_KEY}" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: 6f1f7d2e-3c1a-4b7f-9e2d-7a5c0d8b1e44" \
  --data '{"name":"Ada Lovelace","email":"ada@example.com"}'
```

A key is scoped to the authenticated API key ID and the endpoint. The same key may be used independently on `POST /records`, on `POST /records/bulk`, and by a different API key. Keys are case-sensitive, must contain 1–255 visible ASCII characters, and exactly one header value is accepted. An invalid key returns `400 invalid_idempotency_key`.

The payload fingerprint is SHA-256 over the operation and the normalized payload: names and emails are trimmed, email case is preserved, and bulk record order is preserved. Retrying with the same normalized payload returns the original `201` status and byte-for-byte response body. Retrying with a different normalized payload returns `409 idempotency_key_reused`. A successful entry is retained for 24 hours; after expiry the key can be reused as a new operation. Expired entries are ignored and replaced when the same key is used again. After expiry, a retry is treated as a new request; if the original record still exists, it returns `409 duplicate_record`.

Only successful `201` creations create an entry. Validation errors, duplicate emails, and storage failures roll back without creating one, so a corrected retry may reuse the key. A payload conflict does not alter the existing successful entry. A replayed request does not create records, audit events, or webhook deliveries again. If the original response is lost, retry with the same key and payload to recover the stored response.

While the original request is still processing, a concurrent request with the same key returns `409 idempotency_in_progress` and `Retry-After: 1`. Retry after that delay; the retry either returns the completed original response or, if the original failed, executes normally. The header is ignored on endpoints other than the two record-creation operations.

Retrieve the record using `GET /records/{id}` (requires `records:read`). IDs must be positive base-10 integers without leading zeroes. Email validation requires a valid address with a multi-label domain; the service rejects display-name syntax and malformed domain labels.

List and search records with `GET /records` (requires `records:read`). Results are ordered by creation time and ID. The default order is newest first, and `limit` defaults to 50 with a maximum of 200.

| Query parameter | Meaning |
|---|---|
| `q` | Case-insensitive substring matched against name or email. |
| `name` | Case-insensitive substring matched against name. |
| `email` | Case-insensitive substring matched against email. |
| `created_after` | Inclusive lower bound on creation time (RFC 3339). |
| `created_before` | Inclusive upper bound on creation time (RFC 3339). |
| `limit` | Page size from 1 to 200. |
| `order` | `asc` or `desc`; defaults to `desc`. |
| `cursor` | Opaque `next_cursor` value from the previous page. |

```sh
curl -i -H "Authorization: Bearer ${ATLAS_API_KEY}" \
  "${ATLAS_BASE_URL}/records?q=ada&limit=2&order=asc"
```

```json
{
  "records": [
    {"id":42,"name":"Ada Lovelace","email":"ada@example.com","created_at":"2026-01-01T12:00:00Z","updated_at":"2026-01-01T12:00:00Z"}
  ],
  "next_cursor": "<opaque cursor>"
}
```

Pass `next_cursor` back as `cursor` to fetch the next page. The field is absent when there are no more results. Reuse the same filters and order with a cursor; changing them can produce an inconsistent page. Invalid query parameters return `400 Bad Request` with `invalid_query`, `invalid_limit`, `invalid_cursor`, `invalid_order`, `invalid_timestamp`, or `invalid_time_range`.

Update a record with `PATCH /records/{id}` (requires `records:write`). Send one or both fields; omitted fields stay unchanged, and at least one field is required. Names and emails are trimmed, the email must remain unique under case-insensitive comparison, and `updated_at` advances.

```sh
curl -i -X PATCH "${ATLAS_BASE_URL}/records/42" \
  -H "Authorization: Bearer ${ATLAS_API_KEY}" \
  -H "Content-Type: application/json" \
  --data '{"name":"Ada Byron"}'
```

A successful response is `200 OK` with the updated record. Invalid JSON or fields return `400`, a duplicate email returns `409 duplicate_record`, and a missing record returns `404 not_found`.

Delete a record with `DELETE /records/{id}` (requires `records:write`). Success is `204 No Content`. Deletion records a `record.deleted` audit event and emits a `record.deleted` webhook event when an endpoint subscribes to it.

## API keys and roles

All key and role-management endpoints require `keys:manage`.

- `GET /api-keys` lists safe metadata, including revoked keys. It never returns API keys or stored hashes. Optional query parameters filter by `role` (`reader`, `writer`, or `admin`) and `status` (`active`, `revoked`, `expired`, or `all`). Results are ordered by ID ascending; `after_id` returns later keys and `limit` caps the page at 1–500 entries, defaulting to 100. Use the last returned `id` as the next `after_id`.
- `POST /api-keys` provisions a key from `{"name":"reporting job","role":"reader"}`. An optional `expires_at` accepts an RFC 3339 timestamp; Atlas normalizes it to UTC and requires it to be strictly in the future. Omit it or send `null` for a non-expiring key. Omitted expiry preserves compatibility with existing clients and existing NULL-expiry keys remain valid. The `201` response includes metadata and `api_key` once. It sets `Cache-Control: no-store` and `Pragma: no-cache`.
- `POST /api-keys/{id}/rotate` atomically creates a replacement and revokes the active, non-expired source key. The new secret is returned once with `201` and no-store headers.
- `PATCH /api-keys/{id}/role` changes an active key's role with `{"role":"writer"}`.
- `PATCH /api-keys/{id}/expiry` sets a future expiry with `{"expires_at":"2027-01-01T00:00:00Z"}` or removes it with `{"expires_at":null}`. Revoked or already expired keys return `409 api_key_inactive`; rotate those instead. Expiry changes are audited as `api_key.expiry_changed`.
- `DELETE /api-keys/{id}` revokes an active key.
- `GET /roles` lists the built-in roles and their permissions.

A successful key provisioning response contains safe metadata plus the one-time key value:

```json
{
  "id": 11,
  "public_id": "<opaque-public-selector>",
  "name": "reporting job",
  "role": "reader",
  "created_at": "2026-01-01T12:00:00Z",
  "expires_at": null,
  "api_key": "<returned-once-value>"
}
```

Rotate a key with an empty object to inherit its role and expiry:

```sh
curl -i -X POST "${ATLAS_BASE_URL}/api-keys/11/rotate" \
  -H "Authorization: Bearer ${ATLAS_API_KEY}" \
  -H "Content-Type: application/json" \
  --data '{}'
```

The `201` response contains the replacement `api_key` exactly once and sets `Cache-Control: no-store`. Rotation revokes the source and creates the replacement in one PostgreSQL transaction. You may explicitly provide a new role or a future `expires_at`; an omitted or `null` expiry preserves the source expiry, so rotation never silently removes an existing expiry. A `null` source expiry remains non-expiring. Missing, revoked, expired, or invalid source keys return `404 api_key_not_found`. The last active admin cannot rotate to a non-admin role. Successful rotations are recorded as `api_key.rotated` with old/replacement database IDs and safe role/expiry metadata, never a secret or hash.
The placeholder is illustrative; Atlas returns the actual key only once. Capture it in an approved secret manager. Key list, creation, rotation, role-change, and revocation responses include `expires_at` as an RFC 3339 UTC timestamp or `null`. Expired keys receive the same `401 invalid_api_key` response as other invalid credentials and never reach protected handlers. An expiry equal to the current instant is expired. The last active administrator key cannot be revoked or downgraded; those operations return `409 last_admin_required`.

## Webhooks

Webhook endpoint management requires `keys:manage`. Atlas emits `record.created`, `record.updated`, and `record.deleted` after the corresponding record transaction commits. The transactional outbox means a committed record change always has its matching delivery rows; if the outbox insert fails, the record change fails.

Register an endpoint:

```sh
curl -i -X POST "${ATLAS_BASE_URL}/webhooks" \
  -H "Authorization: Bearer ${ATLAS_API_KEY}" \
  -H "Content-Type: application/json" \
  --data '{"name":"billing","url":"https://example.com/hooks/atlas","event_types":["record.created","record.updated","record.deleted"]}'
```

The `201` response includes safe endpoint metadata and the signing `secret` exactly once. It sets `Cache-Control: no-store`. Store the secret in an approved secret manager. Atlas retains the secret in PostgreSQL so it can sign deliveries; restrict database access accordingly.

```json
{
  "id": 7,
  "name": "billing",
  "url": "https://example.com/hooks/atlas",
  "event_types": ["record.created", "record.updated", "record.deleted"],
  "active": true,
  "created_at": "2026-01-01T12:00:00Z",
  "updated_at": "2026-01-01T12:00:00Z",
  "created_by_key_id": 3,
  "secret": "<returned-once-value>"
}
```

- `GET /webhooks` lists active and inactive endpoints; it never returns secrets.
- `GET /webhooks/{id}` returns one endpoint.
- `PATCH /webhooks/{id}` updates any combination of `name`, `url`, `event_types`, and `active`. At least one field is required. Changing the URL does not rotate the signing secret. Setting `active` to `false` marks pending and in-flight deliveries as `failed`; setting it to `true` reactivates the endpoint without retrying old deliveries. Every update records a `webhook_endpoint.updated` audit event with safe field flags and never the destination URL or secret.
- `POST /webhooks/{id}/rotate-secret` replaces the signing secret and returns the new secret exactly once with `Cache-Control: no-store` and `Pragma: no-cache`. Pending and in-flight deliveries are marked `failed` with `secret rotated` because they may have been queued for the previous secret; replay them after the receiver is updated. A request already in progress can still reach the receiver signed with the previous secret, so accept the old secret briefly during a rotation. If the rotation response is lost, rotate again because the new secret cannot be retrieved later; concurrent rotations are last-write-wins. Inactive endpoints return `409 webhook_inactive`. Each rotation records a `webhook_endpoint.secret_rotated` audit event without the secret.
- `DELETE /webhooks/{id}` deactivates an endpoint. Pending and in-flight deliveries are marked `failed`, and delivery history is retained.
- `GET /webhooks/{id}/deliveries?limit=50` lists deliveries newest first. The limit is 1–200.
- `POST /webhooks/{id}/deliveries/{deliveryID}/replay` re-enqueues a `failed` or `succeeded` delivery. It returns `202 Accepted` with the reset delivery in `pending` status, clears `attempts`, `last_error`, and `delivered_at`, and leaves the event ID and payload unchanged. Replaying a `pending` or `delivering` delivery returns `409 delivery_not_replayable`; replaying against an inactive endpoint returns `409 webhook_inactive`. Consumers should continue deduplicating by `X-Atlas-Delivery` or the event ID because a replay reuses both.

Webhook destinations must be public HTTP or HTTPS URLs. Atlas rejects loopback, private, link-local, multicast, carrier-grade NAT, and other non-public addresses at registration and again while dialing. Redirects are not followed, so a redirect response is a delivery failure.

Deliveries are `POST` requests with a JSON body:

```json
{
  "id": "0123456789abcdef0123456789abcdef",
  "type": "record.created",
  "created_at": "2026-01-01T12:00:00Z",
  "data": {
    "id": 42,
    "name": "Ada Lovelace",
    "email": "ada@example.com",
    "created_at": "2026-01-01T12:00:00Z",
    "updated_at": "2026-01-01T12:00:00Z"
  }
}
```

Each request includes:

| Header | Meaning |
|---|---|
| `X-Atlas-Event` | Event type: `record.created`, `record.updated`, or `record.deleted`. |
| `X-Atlas-Delivery` | Delivery ID. |
| `X-Atlas-Timestamp` | Unix timestamp in seconds used for signing. |
| `X-Atlas-Signature` | `sha256=` followed by the hex HMAC-SHA256 of `timestamp + "." + raw_body`. |

Verify the signature with the endpoint secret before trusting the payload. Reject stale timestamps to limit replay. Retries can repeat a delivery, so use `X-Atlas-Delivery` as an idempotency key.

A delivery succeeds on any `2xx` response. `408`, `429`, and `5xx` responses are retried with exponential backoff; other `4xx` responses and redirects are permanent failures. Atlas makes at most five attempts, with delays of 10s, 20s, 40s, and 80s. Delivery rows move through `pending`, `delivering`, `succeeded`, or `failed`.

A claim records an owner token and an expiry equal to `ATLAS_WEBHOOK_LEASE_DURATION` (default 5m). If a process terminates or shutdown cancels a request before the outcome is recorded, the row remains `delivering`; once the lease expires, a worker can reclaim it and retry it. Only the token that currently owns the claim can mark it `succeeded` or update its retry state, so a stale worker cannot overwrite a newer claim. During application shutdown, Atlas stops claiming new deliveries, waits up to `ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT` (default 10s) for in-flight requests, then cancels outstanding requests and leaves their claims for lease recovery. This preserves at-least-once delivery, not exactly-once delivery: a receiver may accept a request even when Atlas fails to record success, so consumers must deduplicate by `X-Atlas-Delivery` or the event ID.

The delivery list does not include expired records indefinitely. A scheduled `atlas webhook-retention` maintenance command deletes `succeeded` deliveries after 90 days using `delivered_at`, and `failed` deliveries after 180 days using the time they entered the final failed state (`updated_at`). It never deletes `pending` or `delivering` deliveries, including expired claims awaiting recovery, and it does not modify audit events or endpoints. The command is outside the HTTP API and uses a dedicated maintenance role; see [WEBHOOK_RETENTION.md](WEBHOOK_RETENTION.md).

## Audit logs and pagination

`GET /audit-logs` requires `keys:manage` and returns up to 500 events, newest first. The default `limit` is 100. `before_id` is an exclusive cursor: pass the final event ID from the previous page to request older events.

Filters can be combined:

```text
GET /audit-logs?limit=100
GET /audit-logs?limit=100&before_id=123
GET /audit-logs?action=record.created&limit=100
GET /audit-logs?resource_type=authentication&outcome=failure&limit=100
GET /audit-logs?actor_key_id=3&before_id=123
GET /audit-logs?since=2026-01-01T00:00:00Z&until=2026-01-02T00:00:00Z
```

- `action` matches one exact action name.
- `resource_type` is one of `record`, `api_key`, `authentication`, or `webhook_endpoint`.
- `actor_key_id` filters by the API key that performed the action.
- `outcome` is `success` or `failure`.
- `since` and `until` are inclusive RFC 3339 timestamps; `since` must not be after `until`.
- Unknown or repeated query parameters are rejected with `400 invalid_query`.

A successful response has an `events` array:

```json
{
  "events": [
    {
      "id": 122,
      "occurred_at": "2026-01-01T12:00:00Z",
      "actor_key_id": 3,
      "action": "record.created",
      "resource_type": "record",
      "resource_id": 42,
      "details": {}
    },
    {
      "id": 121,
      "occurred_at": "2026-01-01T11:59:58Z",
      "action": "authentication.attempt",
      "resource_type": "authentication",
      "details": {"reason": "invalid_credential"},
      "request_id": "0123456789abcdef0123456789abcdef",
      "outcome": "failure"
    }
  ]
}
```

An empty page is returned as `{"events":[]}`. Events record successful record creation, update, and deletion, plus API-key creation, rotation, role changes, expiry changes, and revocation. API-key expiry changes are recorded as `api_key.expiry_changed` with the new timestamp or `none`. Webhook endpoint creation, update, secret rotation, and deactivation are recorded as `webhook_endpoint.created`, `webhook_endpoint.updated`, `webhook_endpoint.secret_rotated`, and `webhook_endpoint.deleted` with safe event-type and field metadata, never the destination URL or signing secret. Webhook delivery replays are recorded as `webhook_delivery.replayed` with the delivery ID in `details`. Authentication attempts are recorded as `authentication.attempt` with `outcome` set to `success` or `failure` and the originating `request_id` when available. Successful authentication events include the key ID; failures omit `actor_key_id` and `resource_id` and include a bounded `details.reason` such as `missing_authorization`, `invalid_authorization`, or `invalid_credential`. Authentication auditing is sampled in memory at most once per identity per minute and tracks at most 10,000 identities; identities are never stored. If an authentication audit insert fails, the request returns `503 authentication_unavailable` rather than proceeding. Audit events omit API keys, hashes, record names, emails, webhook URLs, and source addresses. Individual record reads are not recorded.

## Rate limits and overload

Normal application requests share a global in-flight request limit (default 256). Health probes use reserved capacity separate from normal requests: at most 16 liveness handlers and 2 readiness checks run concurrently. The readiness endpoint also bounds each PostgreSQL ping to two seconds, so excess probes fail fast with 503 rather than creating unbounded database work. Protected-route requests use a resolved-client fixed-window budget (default 600 requests per minute) before authentication; after key selector lookup and secret verification, authenticated requests use a per-API-key budget (default 120 per minute) before the last-used/revocation recheck write. These limits can be configured with `ATLAS_MAX_CONCURRENT_REQUESTS`, `ATLAS_RATE_LIMIT_PER_IP`, `ATLAS_RATE_LIMIT_PER_KEY`, and `ATLAS_RATE_LIMIT_WINDOW`. Set either identity rate to `0` to disable that budget; the concurrency limit remains required. Configuration is loaded at startup and requires a restart to change.

Rate-limited requests return `429 Too Many Requests` with the standard JSON error shape and code `rate_limited`. Identity-limit responses include `RateLimit-Limit`, `RateLimit-Remaining`, `RateLimit-Reset` (seconds until reset), and `Retry-After`; normal concurrency overload includes `Retry-After`. Health-reserved-capacity overload returns `503` with `Retry-After` and a safe JSON error.

Source identity comes from the TCP connection's `RemoteAddr` when `ATLAS_TRUSTED_PROXY_CIDRS` is empty, and all forwarding headers are ignored. When the immediate peer is in a configured trusted proxy CIDR, Atlas uses `X-Forwarded-For`, traversed from right to left: trusted hops are skipped, the first valid untrusted address is the client, and malformed entries before that address fall back safely to the immediate peer. Malformed entries to the left of an already-resolved client are ignored. `Forwarded` and `X-Real-IP` are ignored. `X-Forwarded-Proto` is trusted only from a trusted immediate peer, only as exactly one `http` or `https` value; ambiguous or multiple values do not satisfy HTTPS enforcement or produce HSTS. If no usable client address is found, the proxy address is used; malformed direct addresses share one documented `unknown` fallback bucket. Limit state is bounded and in-memory per application instance; it is not coordinated across replicas. When a client table is full, new identities are rejected until expired entries are cleaned up.

## Errors and methods

| Status | Meaning | Common codes |
|---|---|---|
| `400` | Invalid JSON, fields, IDs, pagination, filters, or time range | `invalid_json`, `invalid_record`, `invalid_record_id`, `invalid_api_key_id`, `invalid_webhook`, `invalid_webhook_url`, `invalid_event_type`, `invalid_webhook_id`, `invalid_delivery_id`, `invalid_limit`, `invalid_before_id`, `invalid_action`, `invalid_resource_type`, `invalid_actor_key_id`, `invalid_outcome`, `invalid_since`, `invalid_until`, `invalid_time_range`, `invalid_query`, `invalid_status`, `invalid_after_id`, `invalid_role`, `invalid_expiry` |
| `401` | Missing, malformed, incorrect, revoked, or expired API key | `authentication_required`, `invalid_api_key` |
| `403` | Valid key lacks the required permission | `permission_denied` |
| `404` | Record, active API key, webhook endpoint, or delivery does not exist | `not_found`, `api_key_not_found`, `webhook_not_found`, `delivery_not_found` |
| `405` | Method is unsupported; response includes an `Allow` header | `method_not_allowed` |
| `409` | Duplicate record email, last-admin guard, inactive webhook, non-replayable delivery, or inactive API key | `duplicate_record`, `last_admin_required`, `webhook_inactive`, `delivery_not_replayable`, `api_key_inactive` |
| `413` | Record create/update body exceeds the 1 MiB limit | `request_too_large` |
| `500` | Unexpected record or key-management error | `internal_error` |
| `503` | Storage, authentication, audit, or readiness dependency unavailable | `storage_unavailable`, `authentication_unavailable`, `audit_unavailable`, `not_ready` |

API-key create/role request bodies are limited to 16 KiB; an oversized or malformed key-management JSON body currently returns `400 invalid_json`. Error messages do not contain API keys, hashes, passwords, record contents, or database connection details. All documented responses include `X-Request-ID`.
