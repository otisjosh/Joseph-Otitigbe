# Atlas browser E2E tests

These Playwright tests run against the real Atlas image, the real admin SPA, and a disposable PostgreSQL database. They do not replace the Go contract/PostgreSQL integration tests.

## Local run

Build and start the Compose stack with an isolated project and disposable volume:

```sh
export POSTGRES_PASSWORD=compose-ci-not-a-secret
export ATLAS_PORT=18080
docker compose -p atlas-e2e-local down --volumes --remove-orphans
docker compose -p atlas-e2e-local build
# Test-only limits keep the browser suite from exhausting the production defaults.
# Production defaults are unchanged.
ATLAS_RATE_LIMIT_PER_KEY=10000 ATLAS_RATE_LIMIT_PER_IP=10000 \
  docker compose -p atlas-e2e-local up --detach --no-build
```

Provision a disposable administrator key without printing it to the terminal:

```sh
umask 077
docker compose -p atlas-e2e-local exec -T atlas \
  /atlas provision-key --name e2e-admin --role admin > /tmp/atlas-e2e-admin.json
jq -r '.api_key' /tmp/atlas-e2e-admin.json > /tmp/atlas-e2e-admin-key
rm -f /tmp/atlas-e2e-admin.json
```

Apply the deterministic webhook replay fixture. Direct database setup is required because Atlas intentionally rejects loopback and private webhook destinations through `ValidatePublicURL`; a local receiver cannot be registered through the public API without weakening that control. Signed delivery itself is covered by the Go integration test `TestWebhookWorkerDeliversRecordCreatedEndToEnd` using a local `httptest` receiver. The fixture uses the synthetic `e2e.manual` event type so ordinary record activity from the suite does not create extra deliveries. It only uses existing schema objects and is safe to rerun; reseed it before each local suite run because replaying the delivery changes its state.

```sh
docker compose -p atlas-e2e-local exec -T postgres \
  sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -v ON_ERROR_STOP=1' \
  < web/e2e/fixtures/replay-delivery.sql
```

Run the browser suite. The optional secret sink lets the CI leak scan and JUnit sanitizer cover API keys and webhook secrets generated during the run:

```sh
cd web
npm ci
umask 077
: > /tmp/atlas-e2e-generated-secrets
ATLAS_E2E_BASE_URL=http://127.0.0.1:18080 \
ATLAS_E2E_ADMIN_KEY_FILE=/tmp/atlas-e2e-admin-key \
ATLAS_E2E_SECRET_FILE=/tmp/atlas-e2e-generated-secrets \
ATLAS_E2E_RUN_ID="local-$(date +%s)" \
npx playwright test
```

Clean up:

```sh
docker compose -p atlas-e2e-local down --volumes --remove-orphans
rm -f /tmp/atlas-e2e-admin-key /tmp/atlas-e2e-generated-secrets
```

## Security rules

- Never pass the administrator key as a command-line argument or echo it.
- Playwright screenshots, traces, and video are disabled. The CI reporter writes JUnit XML only.
- Test helpers never include authorization headers, request bodies, response bodies, or one-time secrets in failure messages.
- API keys and webhook secrets are asserted through length/prefix/boolean checks, not printed values.
- API helper responses automatically record any `api_key` or `secret` field, so credentials created through helpers such as `createRoleKey()` are covered without relying on the UI dialog path.
- CI records the administrator key and every test-generated API key or webhook signing secret in a mode-600 file outside the repository, then scans container logs and Playwright output for those exact values before uploading the sanitized JUnit artifact.
- Tests use unique names and emails. Cleanup runs after each test where practical, and CI removes the disposable Compose volume.
- Do not point these tests at production data or production credentials.
