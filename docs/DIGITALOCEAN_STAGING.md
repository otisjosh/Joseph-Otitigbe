# DigitalOcean App Platform staging deployment

This guide defines the reviewed staging contract in
[`deploy/digitalocean/app.staging.yaml.example`](../deploy/digitalocean/app.staging.yaml.example).
It does not provision DigitalOcean resources and does not contain real secrets.

## Scope and approved topology

- DigitalOcean App Platform, one Atlas web service instance.
- Managed PostgreSQL Standard Edition, PostgreSQL 16.
- PostgreSQL reachable over private VPC networking only.
- DigitalOcean Container Registry (DOCR) with immutable SHA-256 image digests.
- A `PRE_DEPLOY` migration job using only the migration role.
- A daily `SCHEDULED` webhook-retention job using only the maintenance role.
- Separate staging and production app specs and credentials.
- No PostgreSQL port published by Atlas or App Platform.

App Platform apps in the `nyc` region can only directly join VPCs in `nyc1`.
Use a VPC in `nyc1` for the staging app and database.

## Required placeholders

Replace every placeholder before submitting the spec:

| Placeholder | Value |
| --- | --- |
| `00000000-0000-0000-0000-000000000000` | Staging VPC UUID from `doctl vpcs list` |
| `atlas-staging.example.com` | Staging hostname |
| `example.com` | DNS zone managed for the staging hostname |
| `atlas-staging/atlas` | DOCR repository containing the Atlas image |
| `sha256:0000...` | Full immutable image digest shared by all three components |
| `<runtime-role-database-url>` | Runtime-role PostgreSQL URL |
| `<migration-role-database-url>` | Migration-role PostgreSQL URL |
| `<maintenance-role-database-url>` | Maintenance-role PostgreSQL URL |
| `<postgres-ca-pem>` | DigitalOcean PostgreSQL CA certificate PEM contents |

The zero UUID, example hostname, example repository, and all-zero digest are
intentionally non-deployable placeholders. They let the spec be parsed and
validated without implying that a resource exists.

## Prerequisites

- An authenticated `doctl` with permission to manage the staging app, VPC,
  database, and DOCR resources.
- A VPC in `nyc1`.
- A Managed PostgreSQL **Standard Edition, PostgreSQL 16** cluster in that VPC.
- A database named `atlas`.
- The cluster CA certificate downloaded from the DigitalOcean control panel.
- A DOCR repository and an Atlas image digest published by the
  `Publish Atlas Image` workflow.
- An App Platform account and a staging hostname.
- An approved secret store for the four database role credentials and CA PEM.
- A reviewed `app.staging.yaml` generated from the example; do not edit the
  example in place with real values.

Do not create or commit a populated app spec. App Platform encrypts `SECRET`
environment values on submission, but the repository must contain placeholders
only.

## PostgreSQL and VPC setup

Create the VPC and database outside this repository change. The database should
be Standard Edition PostgreSQL 16, not the provider default PostgreSQL 18 and not
Advanced Edition. Atlas currently requires a downloadable PEM CA and uses
underscore role names; the Standard Edition contract matches those requirements.

Create the application database:

```sh
doctl databases db create <database-cluster-id> atlas
```

Retrieve the private hostname:

```sh
doctl databases connection <database-cluster-id> --private --format Host
```

Use the private hostname in all three role-scoped URLs. Do not use the public
hostname. The URL shape is:

```text
postgres://atlas_runtime:<runtime-password>@<private-host>:<port>/atlas?sslmode=verify-full
postgres://atlas_migrator:<migration-password>@<private-host>:<port>/atlas?sslmode=verify-full
postgres://atlas_maintenance:<maintenance-password>@<private-host>:<port>/atlas?sslmode=verify-full
```

`ATLAS_DATABASE_SSL_MODE=verify-full` is authoritative. Atlas applies it to every
database command and does not fall back to `require`, `prefer`, or `disable`.

### Private networking and trusted sources

After the App Platform app exists, add it as a database trusted source:

```sh
doctl databases firewalls append <database-cluster-id> --rule app:<app-id>
doctl databases firewalls list <database-cluster-id>
```

Do not leave public or broad operator CIDRs as permanent trusted sources. If an
operator temporarily needs database access for the one-time bootstrap, remove
that rule after provisioning. Do not expose the PostgreSQL port through Atlas or
App Platform.

The App Platform app must have the same VPC as the database. If the app and
database are not in the same VPC, App Platform cannot use the database private
hostname.

### Connection budget

The app spec uses a maximum of five connections per Atlas process. The database
plan must have enough backend connections for the runtime service, migration,
one-time provisioning, maintenance, and administration:

```text
database connection limit >= (5 x Atlas instances)
                            + migration reserve
                            + provisioning reserve
                            + maintenance and administration reserve
                            + headroom
```

A 1 GiB Managed PostgreSQL plan provides 22 backend connections; a 2 GiB plan
provides 47. Use at least 2 GiB for staging, or lower
`ATLAS_DB_POOL_MAX_CONNS` and keep one-shot work sequential.

The app spec sets `ATLAS_DB_POOL_MAX_CONN_IDLE_TIME=2m` as a conservative value
below DigitalOcean's VPC NAT idle expiration. Confirm the observed timeout in
staging before increasing it.

## DOCR image publishing and digest promotion

The `Publish Atlas Image` workflow (`.github/workflows/publish-image.yml`) is the
supported image-publishing path for staging and production. It runs after the
`Go CI` workflow completes and only when all of these are true:

- The triggering run concluded successfully.
- The triggering event was a push, not a pull request.
- The head branch is `main`.
- The head repository is this repository, not a fork.

The workflow checks out the exact `github.event.workflow_run.head_sha` validated
by Go CI, builds the repository `Dockerfile` once, pushes the image to DOCR with
the full Git commit SHA as its tag, captures the registry SHA-256 digest, and
validates the digest before reporting it. The digest is the authoritative
deployment reference; the Git-SHA tag is only a convenience tag. Pull requests,
forks, and feature branches cannot publish.

### Required repository configuration

Configure these in GitHub repository settings. Do not commit their values.

| Name | Kind | Purpose |
| --- | --- | --- |
| `DIGITALOCEAN_ACCESS_TOKEN` | Actions secret | Authenticates `doctl registry login`; use a dedicated token with DOCR write access. |
| `DOCR_REGISTRY_NAME` | Actions variable | DigitalOcean registry name, for example `atlas-staging`. |
| `DOCR_REPOSITORY` | Actions variable | Repository inside the registry, for example `atlas`. |

The registry host is fixed to `registry.digitalocean.com`. The workflow requests
a 900-second registry credential, logs out when finished, and never passes
credentials into Docker build arguments or image layers.

### Retrieve the published digest

Open the successful `Publish Atlas Image` run. The job summary contains the Git
commit, registry, repository, tag, digest, and immutable image reference.
Download the `atlas-image-digest-<run-id>-<run-attempt>` artifact; its
`atlas-image-digest.json` contains the same fields. The immutable reference has
this shape:

```text
registry.digitalocean.com/<DOCR_REGISTRY_NAME>/<DOCR_REPOSITORY>@sha256:<digest>
```

Do not use a tag, including the Git-SHA tag, as a deployment reference.

### Update the staging spec

1. Copy the digest from the job summary or artifact.
2. In a reviewed `app.staging.yaml` rendered from
   `deploy/digitalocean/app.staging.yaml.example`, set the `image.digest` value
   in the `atlas` service, the `migrate` job, and the `webhook-retention` job to
   that same digest.
3. Keep `registry_type: DOCR` and the repository aligned with the published
   image. Do not add a mutable `tag`.
4. Validate the digest and immutable reference:

   ```sh
   sh deploy/digitalocean/validate-image-digest.sh \
     "sha256:<digest>" \
     "registry.digitalocean.com/<registry>/<repository>@sha256:<digest>"
   ```

5. Run `doctl apps spec validate --schema-only app.staging.yaml` and
   `go test -count=1 ./deploy/...` before submitting the reviewed spec.

All three components must use the same digest:

- web service `atlas`
- `migrate` job
- `webhook-retention` job

App Platform does not automatically update a digest-based deployment when a new
image is pushed. Promotion is an explicit reviewed action.

### Production promotion and rollback

- A staging deployment must use the exact digest published by CI.
- Production promotion must reuse the exact digest already validated in
  staging. Do not rebuild the image for production.
- Production deployment requires a separate explicit approval and separate
  production credentials. This repository does not automatically deploy.
- Use a separately reviewed production configuration with the same immutable
  digest; this repository does not include an automatically deployed production
  App Spec.
- Record each known-good digest in the deployment runbook. Rollback must use a
  previously recorded, known-good digest, not a rebuild or a mutable tag.

## Environment-variable and secret separation

The app spec uses App Platform's environment structure:

```yaml
envs:
  - key: EXAMPLE
    scope: RUN_TIME
    type: GENERAL
    value: example
  - key: EXAMPLE_SECRET
    scope: RUN_TIME
    type: SECRET
    value: <placeholder>
```

Required separation:

| Component | Database URL | Other credentials |
| --- | --- | --- |
| `atlas` web service | `DATABASE_URL` using `atlas_runtime` | No bootstrap, migration, or maintenance URL/password |
| `migrate` job | `ATLAS_MIGRATION_DATABASE_URL` using `atlas_migrator` | No runtime, bootstrap, or maintenance URL/password |
| `webhook-retention` job | `ATLAS_MAINTENANCE_DATABASE_URL` using `atlas_maintenance` | No runtime, bootstrap, or migration URL/password |

All components receive the PostgreSQL CA certificate as an encrypted
`ATLAS_DATABASE_CA_CERT` value and `ATLAS_DATABASE_SSL_MODE=verify-full`. Preserve
the PEM newlines when entering the secret; do not replace them with a file path
or an escaped single-line string.

Role names are not credentials. The components receive the role names needed
for Atlas's identity and privilege checks, including `ATLAS_BOOTSTRAP_ROLE=doadmin`.
They must not receive `ATLAS_BOOTSTRAP_DATABASE_URL`, bootstrap passwords, or a
bootstrap `PGPASSWORD`.

The spec deliberately does not use App Platform's `databases` attachment. That
attachment exposes a single database user and could inject a `DATABASE_URL` that
conflicts with Atlas's separate-role model. Store the three role-scoped URLs as
encrypted App Platform environment variables instead.

## One-time bootstrap procedure

Provisioning is not part of the normal application deployment. Keep bootstrap
credentials out of the web service and the steady-state app spec.

1. Create the staging VPC, Managed PostgreSQL cluster, and `atlas` database.
2. Download the Standard Edition CA certificate and store the PEM in the secret
   manager.
3. Use the digest published by the `Publish Atlas Image` workflow for the
   reviewed commit. Do not build or push an ad hoc image for staging.
4. Create the App Platform app with a temporary VPC-connected bootstrap job, or
   run the bootstrap from an approved VPC-connected operator host.
5. Run the existing `provision` command as `doadmin`:

   ```sh
   docker run --rm \
     --env ATLAS_BOOTSTRAP_DATABASE_URL \
     --env ATLAS_BOOTSTRAP_ROLE=doadmin \
     --env ATLAS_MIGRATION_ROLE=atlas_migrator \
     --env ATLAS_RUNTIME_ROLE=atlas_runtime \
     --env ATLAS_MAINTENANCE_ROLE=atlas_maintenance \
     --env ATLAS_DATABASE_NAME=atlas \
     --env ATLAS_DATABASE_SSL_MODE=verify-full \
     --env ATLAS_DATABASE_CA_CERT \
     --env ATLAS_MIGRATION_PASSWORD \
     --env ATLAS_RUNTIME_PASSWORD \
     --env ATLAS_MAINTENANCE_PASSWORD \
     --env ATLAS_PROVISION_MODE=upgrade \
     --entrypoint /atlas \
     registry.digitalocean.com/<registry>/atlas@sha256:<digest> provision
   ```

   Source every credential from the secret manager. The bootstrap URL must use
   the private hostname and `doadmin`. Do not put this command or its environment
   in the app spec or source control.
6. Remove the temporary bootstrap job and bootstrap credentials. Add the App
   Platform app as a database trusted source.
7. Run the migration job or the explicit migration command, then verify the
   runtime ACL with `db-check` from a controlled operator path.

The bootstrap procedure must be validated against the real DigitalOcean cluster.
The current `provision` implementation is tested locally with a superuser-like
bootstrap; DigitalOcean's `doadmin` is not a superuser. If provisioning fails,
stop and fix the provisioning logic rather than granting broad privileges.

## Migration job

The `migrate` job is a `PRE_DEPLOY` job:

```yaml
run_command: /atlas migrate
```

It receives only the migration role URL, CA, role names, database name, TLS,
migration timeouts, and pool settings. It does not receive the runtime URL,
maintenance URL, or bootstrap URL.

Do not add a second pre-deployment provisioning job and assume App Platform will
run jobs in a fixed order. Provisioning is a one-time controlled operation.
The migration job is the only pre-deploy database job in the app spec.

`atlas migrate` remains strict. It applies forward migrations, reconciles runtime
and maintenance ACLs, and refuses to run against a schema it does not embed.

## Webhook-retention job

The retention job is scheduled daily at 03:00 UTC:

```yaml
kind: SCHEDULED
schedule:
  cron: "0 3 * * *"
  time_zone: UTC
run_command: /atlas webhook-retention
```

It receives only the maintenance role URL, CA, role names, database name, TLS,
retention limits, and pool settings. It never receives runtime, migration, or
bootstrap credentials.

A failure exits nonzero and is visible in the App Platform job invocation. Check
the structured `webhook_retention_completed` or `webhook_retention_failed` log
events. Do not route maintenance credentials to the web service.

## Validation commands

Validate the YAML and the repository contract locally:

```sh
doctl apps spec validate --schema-only deploy/digitalocean/app.staging.yaml.example
doctl apps spec validate deploy/digitalocean/app.staging.yaml.example
go test -count=1 ./deploy/...
```

The `--schema-only` form validates the App Spec schema without resolving
DigitalOcean resources. The full form requires an authenticated DigitalOcean API
client; it cannot be completed without `doctl auth init` or a
`DIGITALOCEAN_TOKEN`. In an environment without credentials it fails with an
access-token error; do not report that as a successful full App Spec validation.

The Go contract test parses the YAML independently and checks:

- DOCR registry type, repository, SHA-256 digest, and no mutable tag.
- The same digest and repository across web, migration, and retention.
- Exactly one `atlas` web service and the required `migrate` and
  `webhook-retention` jobs.
- Readiness `/readyz` and liveness `/healthz` checks on port 8080.
- One web-service instance, graceful termination, and the expected commands.
- The daily 03:00 UTC retention schedule.
- Verified PostgreSQL TLS and CA presence in every database component.
- Role-specific URLs and absence of bootstrap, migration, maintenance, and
  runtime credentials from the wrong components.
- No committed actual secret values; `SECRET` values must be placeholders.
- No App Platform database attachment, public metrics listener, or trusted proxy
  CIDR configuration.

The same test suite parses `.github/workflows/publish-image.yml` and verifies
that it is restricted to successful `main` pushes, checks out the validated SHA,
pins actions to full commit SHAs, builds once, uses a short-lived registry
login, validates the captured digest, and does not expose credentials.

A rendered spec must replace the placeholders before deployment. Do not validate
a spec containing real secrets in a public CI log.

## Deployment sequence

1. Render `app.staging.yaml` from the example using an approved secret manager.
2. Run `doctl apps spec validate app.staging.yaml` after authentication.
3. Create or update the staging app with the immutable digest.
4. Confirm the app is in the VPC and is a database trusted source.
5. Confirm the `migrate` pre-deploy job succeeds.
6. Confirm the web service passes `/readyz` and `/healthz`.
7. Run a controlled `db-check` and verify role separation.
8. Verify the retention job with a manual invocation or the next scheduled run.
9. Record the image digest, app ID, database cluster ID, VPC ID, and validation
   results in the staging runbook.

## Remaining external staging tests

These cannot be completed by repository tests alone:

- A real `Publish Atlas Image` run with the configured DOCR secret and repository
  variables, including the actual registry push and digest capture.
- The separate production approval and promotion path.
- `doctl apps spec validate` with an authenticated account.
- App Platform creation and deployment with a real DOCR digest.
- Real `doadmin` provisioning and ownership transfer.
- Private-host resolution from the App Platform VPC.
- Public database access being blocked after trusted-source restriction.
- PostgreSQL CA PEM wiring through App Platform encrypted environment values.
- App Platform `X-Forwarded-Proto` and client-IP behavior.
- App Platform `do-connecting-ip` support, which Atlas does not currently read.
- VPC NAT idle-connection behavior and the chosen pool idle time.
- Migration job failure behavior and deployment rollback behavior.
- Whether App Platform rollback re-runs the old `PRE_DEPLOY` migration job; a
  strict older migrator may reject a newer schema. Test this against the real
  platform before relying on rollback.
- Scheduled retention execution and failure reporting.
- Graceful termination behavior during a real App Platform deployment.

## Proxy, HTTPS, and client-IP limitation

Do not set `ATLAS_REQUIRE_HTTPS=true` and do not invent `ATLAS_TRUSTED_PROXY_CIDRS`.
App Platform proxy and client-IP behavior has not been verified for this Atlas
deployment. Atlas currently trusts `X-Forwarded-For` and `X-Forwarded-Proto` only
from configured trusted peers; App Platform documents `do-connecting-ip` as its
client-IP header, which Atlas does not yet support.

The app spec therefore sets `ATLAS_REQUIRE_HTTPS=false`. App Platform still
provides its own HTTPS ingress and the staging domain sets a minimum TLS version,
but Atlas-side HTTPS enforcement, HSTS, and per-client IP rate limiting must not
be claimed as validated until a controlled staging canary proves the platform
contract.

## Rollback and schema compatibility

Atlas is forward-only. Application rollback does not reverse database migrations.
The app binary accepts schema 17–18, while `atlas migrate` remains strict and
will not run against a schema it does not embed.

Test the platform behavior before relying on rollback:

- Deploy schema 17 with the matching image.
- Deploy schema 18 with the newer image and confirm the old service can still
  serve during overlap.
- Attempt an App Platform rollback to the older app spec and determine whether
  the old `PRE_DEPLOY` migration job runs and fails against schema 18.
- If rollback is blocked, use a documented service-only rollback procedure or a
  separate migration release path; do not force an older migrator to run.

## Boundaries

This guide and the example spec do not:

- Create a VPC, database, registry, app, or deployment.
- Configure real secrets.
- Publish PostgreSQL ports.
- Expose the metrics listener.
- Enable Atlas HTTPS enforcement or trusted proxy CIDRs.
- Change database migrations or application code.
- Replace the existing Docker Compose or CI deployment contracts.
