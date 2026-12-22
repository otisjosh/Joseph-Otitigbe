# Contributing to Atlas

Thanks for helping improve Atlas.

## Workflow
1. Create a focused branch from `main`.
2. Keep changes small and explain their purpose in the pull request.
3. Add or update tests for behavior changes. Database changes need versioned migrations and PostgreSQL integration tests.
4. Run the checks below before opening a pull request. PostgreSQL integration tests require `DATABASE_URL` and `ATLAS_TEST_ADMIN_DATABASE_URL`; set `ATLAS_DATABASE_SSL_MODE=disable` only for a trusted local test database. The migration and runtime roles are described in [docs/DATABASE_ROLES.md](docs/DATABASE_ROLES.md).

## Required checks
```sh
go run ./cmd/atlas provision
go run ./cmd/atlas migrate
go run ./cmd/atlas db-check
go test ./cmd/... ./internal/...
go test -race ./cmd/... ./internal/...
go test -cover ./cmd/... ./internal/...
go vet ./cmd/... ./internal/...

cd web
npm ci
npm run lint
npm run build
npm run coverage
npm run api:check
```

Browser end-to-end tests run against a disposable Compose stack and are documented in [`web/e2e/README.md`](web/e2e/README.md). They are part of CI and must pass when dashboard or API behavior changes.

The explicit Go package patterns keep the checks scoped to the Go modules rather than the npm dependency tree under `web/node_modules`.

Pull requests should describe the behavior changed, note any API or configuration impact, and include relevant test results. Do not include credentials, customer data, or generated build output such as `web/dist` and `web/coverage`. The generated API types at `web/src/api/schema.d.ts` are checked in and verified by `npm run api:check`.
