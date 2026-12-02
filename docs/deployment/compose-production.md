# Compose production deployment

This deployment places Caddy at the public edge, the Next.js console and Council
behind it, and the Workspace Runner on the private application network. Caddy
is the only service that publishes host ports (`80` and `443`). Council has a
separate egress network solely so that it can call configured model providers;
it does not publish a Council port.

## Prerequisites

- Docker Engine with the Docker Compose v2 plugin.
- A DNS name that resolves to this host, plus a TLS certificate and private key
  for that name. Caddy uses supplied certificates; this Compose file does not
  obtain certificates automatically.
- Strong, unique values for the initial administrator password and Runner token.

Run all commands below from the repository root. Create the local environment
file, which is ignored by Git:

```powershell
Copy-Item deploy/.env.example deploy/.env
```

If `deploy/.env` already exists from an earlier release, add the new image
namespace and state-directory entries shown in the example; deployment scripts
do not overwrite or rewrite operator secrets.

Set these required values in `deploy/.env` (or inject them from the deployment
platform's secret manager):

| Variable | Purpose |
| --- | --- |
| `COUNCIL_BOOTSTRAP_SUBJECT` | Initial RBAC administrator login name. The example uses `admin`. |
| `COUNCIL_BOOTSTRAP_PASSWORD` | Strong password for that administrator. |
| `RUNNER_TOKEN` | Long random shared secret used by Council to authenticate to the private Runner gRPC service. |
| `AICOUNCIL_IMAGE_NAMESPACE` | GHCR namespace containing the three application images, such as `ghcr.io/your-github-owner`. |
| `AICOUNCIL_BACKUP_KEY` | 32-byte hex key used to encrypt full state snapshots; retain it outside this host. |
| `WORKSPACE_DIRECTORY` | Host directory mounted into Runner as `/workspace`; default `../workspaces`. |
| `BACKUP_DIRECTORY` | Host directory for encrypted archives; default `../.data/backups`. |
| `TLS_CERT` | Certificate path *inside the Caddy container*, normally `/certs/tls.crt`. |
| `TLS_KEY` | Private-key path *inside the Caddy container*, normally `/certs/tls.key`. |
| `TLS_CERT_DIRECTORY` | Host directory mounted read-only at `/certs`; by default `./certs`, relative to `deploy/`. |

For the default paths, place the certificate at `deploy/certs/tls.crt` and the
key at `deploy/certs/tls.key`, retain `TLS_CERT=/certs/tls.crt` and
`TLS_KEY=/certs/tls.key`, and set `TLS_CERT_DIRECTORY=./certs`. If the host
directory changes, the two TLS file variables still refer to the `/certs`
container mount, not host paths. Keep `deploy/.env`, certificates, private keys,
and all provider credentials out of source control.

`OPENAI_API_KEY`, `DEEPSEEK_API_KEY`, and `ANTHROPIC_API_KEY` are optional.
Their matching `*_MODEL` values are optional model overrides. Configure only
providers that the installation is allowed to use; Council needs its egress
network for these API calls.

## Validate and install

The validation helper supplies temporary non-secret placeholders only for
Compose interpolation and restores the calling shell environment afterwards:

```powershell
powershell -ExecutionPolicy Bypass -File deploy/validate-compose.ps1
```

It verifies `docker compose config`; it does not read certificate contents or
start containers. Production images are published by the tag-based release
workflow and are pulled by the deployment command; do not build production
images on the target host.

```powershell
powershell -ExecutionPolicy Bypass -File deploy/deploy.ps1 -ReleaseTag vX.Y.Z
docker compose --env-file deploy/.env -f deploy/docker-compose.yml ps
docker compose --env-file deploy/.env -f deploy/docker-compose.yml logs --follow
```

Replace `vX.Y.Z` with a successfully published stable release tag. The first
install does not need a prior deployment state; upgrades require the state
manifest created by this command.

The services restart with `unless-stopped`. Caddy waits for the web console and
Council liveness checks; Council waits for Runner health before it starts. The
Council container health check uses `/readyz`, which also checks its SQLite
connection and Runner gRPC connectivity. `/readyz` is internal and is not
routed by Caddy.

## First login and checks

After DNS and TLS are in place, open `https://your-domain/login` and sign in
using `COUNCIL_BOOTSTRAP_SUBJECT` and `COUNCIL_BOOTSTRAP_PASSWORD`. Confirm that
the administrator can reach `/admin/users`. Keep the required Compose variables
in the deployment secret store (not in Git), rotate them according to the
organization's secret policy, preserve ordinary administrator accounts, and
keep RBAC enabled.

Check public ingress with:

```powershell
curl.exe -f https://your-domain/healthz
docker compose --env-file deploy/.env -f deploy/docker-compose.yml ps
```

Only `/api/*`, `/healthz`, and the web application are routed by Caddy.
`/metrics` is deliberately not public. Compose includes an internal Prometheus
service on the private `app` network; it scrapes Council every 15 seconds and
stores up to 30 days or 2 GB of samples in a persistent volume. Prometheus
publishes no host port. Do not expose either `/metrics` or Prometheus through public Caddy
routes without access controls.

Council exports bounded-cardinality HTTP status and latency, authentication
failure, permission denial, rate-limit, task, Council run, approval, Runner
execution latency/failure, and Provider call/error/retry/cost metrics. Provider
labels are restricted to `openai`, `anthropic`, `deepseek`, or `other`; request,
user, workspace, task, model, and credential values are never used as labels.
It also reports SQLite busy/locked errors and the time spent waiting before
those errors were returned.
Provider cost values are estimates in integer microdollars based on the
configured model price table, not billing totals from the provider.
SQLite lock-wait samples are recorded when a SQLite busy/locked error is
returned, including the time spent waiting before that error; successful waits
are not separately observable with the configured SQLite driver. Import
[`deploy/grafana/dashboard.json`](../../deploy/grafana/dashboard.json) into
Grafana and select the Prometheus datasource to view HTTP, Council, Runner,
Provider, security, cost, and SQLite panels.

## CI and release pipeline

The `ci` workflow runs Go tests and `go vet`, Web tests and production build,
Linux Chromium Playwright E2E, deployment contracts, and local image builds.
Pushing a stable `vX.Y.Z` tag calls the same CI workflow before `release-images`
publishes Council, Runner, and Web images under both the version tag and the
source commit SHA. It then starts those exact version-tagged images in a
disposable Compose stack and runs the HTTPS smoke test. This pipeline does not
deploy to the pilot host.

To request an approval-gated release-readiness check for `master`, use the
GitHub UI: **Actions → ci → Run workflow → master → Run workflow**. After the
validation jobs succeed, `release-readiness` targets the `production` GitHub
Environment. A repository administrator must configure required reviewers in
**Settings → Environments → production** for this job to actually pause for
human approval. Approving it only records that the commit is ready for a
separate release decision; it does not publish an image or deploy to a host.

The manually dispatched `release-readiness` job remains a separate approval
record; it does not publish or deploy. The tag-driven release pipeline is the
required image publication and smoke-test gate.

## Backup, upgrade, and rollback

`backup.ps1` stops Council and Runner, captures the Council database and
artifacts, Runner idempotency database, and mounted workspace into one
authenticated encrypted archive, then restores the services' prior running
state. The backup directory must be protected and the backup key retained
separately.

```powershell
powershell -ExecutionPolicy Bypass -File deploy/backup.ps1
powershell -ExecutionPolicy Bypass -File deploy/restore-verify.ps1 -Archive .data/backups/<archive>.aicb
```

`restore-verify.ps1` decrypts into a disposable container directory, requires
both workspace and Runner database snapshots, and checks SQLite integrity. To
recover the contents for an operator-controlled restoration, stage them into a
new access-restricted directory:

```powershell
powershell -ExecutionPolicy Bypass -File deploy/restore-stage.ps1 -Archive .data/backups/<archive>.aicb -Destination .data/recovery/<incident-id>
```

This staging command never overwrites live data. It produces `council.db`,
`runner.db`, `artifacts/`, and `workspace/` under the new destination; stop
Council and Runner before any operator-managed copy-back. The workspace is a
host bind directory (`WORKSPACE_DIRECTORY`), not a named volume. Caddy
certificates and Prometheus history are intentionally outside the application
snapshot.

For every installation and upgrade, use the same release command after the tag
pipeline succeeds:

```powershell
powershell -ExecutionPolicy Bypass -File deploy/deploy.ps1 -ReleaseTag vX.Y.Z
```

The command requires a stable semantic-version tag, pulls published images
without building on the host, takes a full snapshot before replacing a running
release, checks container and public HTTPS health, and automatically restores
the prior image tag if activation or health checks fail. An explicit manual
rollback pulls and activates the prior tag:

```powershell
powershell -ExecutionPolicy Bypass -File deploy/rollback.ps1 -ReleaseTag vX.Y.Z
```

Graceful stop preserves named volumes. Avoid `docker compose down --volumes`,
which deletes Council, Runner, and Caddy data.
