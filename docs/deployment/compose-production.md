# Compose production deployment

This deployment places Caddy at the public edge, the Next.js console and Council
behind it, and the Workspace Runner on the private application network. Caddy
is the only service that publishes host ports (`80` and `443`). Council has a
separate egress network solely so that it can call configured model providers;
it does not publish a Council port.

Keep Council replicas at **one** and its SQLite database on a local filesystem,
never a network filesystem. Council locks the database inode before opening it;
this single-instance guard does not provide multi-instance or HA support. Runner
defaults to shared mode, which continues to deny workspace context reads and
patch/command execution. Supported file access now uses pinned directory
capabilities; OS command sandboxing and the other multi-instance requirements
remain unfinished. Windows Runner capability access fails closed pending native
filename-alias validation; see the platform limits in `docs/operations/single-host.md`.
See [the safety and ownership limits](../operations/single-host.md#council-sqlite-instance-ownership)
before deployment.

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

Set these required values in `deploy/.env` (or inject them from the deployment
platform's secret manager):

| Variable | Purpose |
| --- | --- |
| `COUNCIL_BOOTSTRAP_SUBJECT` | Initial RBAC administrator login name. The example uses `admin`. |
| `COUNCIL_BOOTSTRAP_PASSWORD` | Strong password for that administrator. |
| `RUNNER_TOKEN` | Long random shared secret used by Council to authenticate to the private Runner gRPC service. |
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
Their matching `*_MODEL` values are optional model overrides. For environment-
configured Magpie, set both `MAGPIE_API_KEY` and `MAGPIE_MODEL`; the latter uses
Magpie's `provider/model` ID. `MAGPIE_BASE_URL` is server-side configuration and
defaults to `http://127.0.0.1:3425/v1`.

That loopback default works when Council and Magpie share a host network
namespace. In this Compose stack, `127.0.0.1` is the Council container itself,
not the Docker host. To reach a host-installed Magpie, set `MAGPIE_BASE_URL` to
an address reachable from Council (on Linux, a local Compose override may map
`host.docker.internal` to `host-gateway`). Magpie must listen on a reachable
interface; network access requires an enabled Magpie Gateway Key. Put that key
in the Magpie profile's Gateway Key field or `MAGPIE_API_KEY`, and restrict the
Magpie listener with its allowed-address controls and the host firewall. Treat
`MAGPIE_BASE_URL` as a trusted server-side destination: Council sends the
Gateway Key and request payload there. Use only trusted endpoints and HTTPS
across untrusted networks. Do not publish the Magpie port publicly. Configure
only providers that the installation is allowed to use; Council needs its egress
network for these API calls.

## Validate and start

The validation helper supplies temporary non-secret placeholders only for
Compose interpolation and restores the calling shell environment afterwards:

```powershell
powershell -ExecutionPolicy Bypass -File deploy/validate-compose.ps1
```

It verifies `docker compose config`; it does not read certificate contents or
start containers. Then build and start the stack:

```powershell
docker compose --env-file deploy/.env -f deploy/docker-compose.yml up -d --build
docker compose --env-file deploy/.env -f deploy/docker-compose.yml ps
docker compose --env-file deploy/.env -f deploy/docker-compose.yml logs --follow
```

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
labels are restricted to `openai`, `anthropic`, `deepseek`, `magpie`, or `other`; request,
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

## GitHub Actions CI and release readiness

The repository's `ci` workflow runs automatically for pushes and pull requests.
It runs the Go test suite and `go vet`, Web Vitest and production build, Linux
Chromium Playwright E2E, deployment Compose-build configuration checks, and a
local build of the Council, Runner, and Web images. The image build is only a
build validation: CI does not push images, deploy this Compose stack, or read
Provider API keys.

To request an approval-gated release-readiness check for `master`, use the
GitHub UI: **Actions → ci → Run workflow → master → Run workflow**. After the
validation jobs succeed, `release-readiness` targets the `production` GitHub
Environment. A repository administrator must configure required reviewers in
**Settings → Environments → production** for this job to actually pause for
human approval. Approving it only records that the commit is ready for a
separate release decision; it does not publish an image or deploy to a host.

This CI approval is deliberately separate from Compose operations. The operator
with access to the deployment host must still supply certificates and secrets,
then explicitly validate and start the stack using the commands in this guide.

## Upgrade, stop, and data

To deploy a new checked-out version, validate, rebuild, and reconcile services:

```powershell
powershell -ExecutionPolicy Bypass -File deploy/validate-compose.ps1
docker compose --env-file deploy/.env -f deploy/docker-compose.yml up -d --build
```

For a graceful stop that preserves persistent data, allow services up to 30
seconds to finish before removing containers:

```powershell
docker compose --env-file deploy/.env -f deploy/docker-compose.yml stop -t 30
docker compose --env-file deploy/.env -f deploy/docker-compose.yml down
```

`down` does not remove the named volumes. The stack persists Caddy state in
`caddy-data` and `caddy-config`, Council SQLite state and artifacts in
`council-data`, Runner idempotency state in `runner-data`, and Prometheus history
in `prometheus-data`. The Runner's
`/workspace` is **not** a named volume: it is the host directory selected by
`WORKSPACE_DIRECTORY` (default `../workspaces`) and bind-mounted by Compose.
The regular `deploy/backup.ps1` archive covers Council DB, Runner DB, and
artifacts only; it deliberately does not cover that external workspace, Caddy
state, or Prometheus history. Protect those named volumes separately when they
are needed for recovery. TLS certificate/key files are also external bind mounts.

Back up the external workspace separately with the dedicated operation below.
It requires Python 3.8 or newer on the host, using only its standard library;
the PowerShell scripts are thin wrappers. Workspace backup stops the running
Council and Runner services, verifies both are stopped before scanning and
again before publishing, and restarts only those that were previously running
in a finally path. Restart failures are reported even after an archive succeeds.
Stop all other workspace writers yourself, keep Compose lifecycle control
exclusive, and keep the workspace and backup/restore parent directories under
the operator's control throughout the operation. Restore requires stopped writers.

```powershell
pwsh -File deploy/workspace-backup.ps1
pwsh -File deploy/workspace-restore.ps1 `
  -Archive .data/backups/aicouncil-workspace-YYYYMMDD-HHMMSS-MICROSECONDS.zip `
  -Destination ../workspaces-restored
```

Without PowerShell, invoke the same implementation directly:

```sh
python3 -B deploy/workspace_archive.py backup --quiesce-compose --workspace-directory /srv/aicouncil/workspaces --backup-directory /srv/backups
python3 -B deploy/workspace_archive.py restore --archive /srv/backups/aicouncil-workspace-YYYYMMDD-HHMMSS-MICROSECONDS.zip --destination /srv/aicouncil/workspaces-restored
```

With no explicit workspace path, the backup reads `WORKSPACE_DIRECTORY` from
the process environment first, then `deploy/.env`, with `../workspaces` as the
Compose default. Relative values from this configuration are resolved from the
directory of the selected Compose file (including a custom `--compose-file`).
Simple quoted literals and inline comments are supported; interpolated/escaped
Compose values require an explicit `-WorkspaceDirectory` (CLI:
`--workspace-directory`) containing the actual resolved host path. Explicit
relative paths use the current working directory. Verify that this selects the
same directory as the running Compose deployment.

The optional `-Output` / `--output` is a `.zip` **file name inside** the backup
directory, never an alternate path. That directory must be outside the workspace.
Backup never overwrites an existing archive. Restore requires an existing,
link-free parent directory and a destination that does not exist, including a
dangling link. It verifies the manifest, every file size and SHA-256, and ZIP
integrity in a private staging directory before publishing the result without
replacing any destination. Failed operations remove their temporary archive or
staging tree. Publication requires a filesystem supporting hard links for backup;
restore supports Windows or Linux with `renameat2(RENAME_NOREPLACE)` and fails
closed when that operation is unavailable.

The versioned archive uses separate metadata and payload namespaces, so a
workspace's own `manifest.json` is ordinary data. It includes regular file bytes,
hidden files, empty directories, and file/directory/root modification times
(subject to destination filesystem precision). On POSIX it also restores only
the ordinary `rwx` permission bits, including executable bits. It does **not**
preserve owners/groups, ACLs, extended attributes, Windows attributes, creation
or access times, special mode bits, sparse allocation, or hard-link identity.
Links/reparse points and special files are rejected, including links in the
source root or its ancestors and in backup/restore parent paths. Portable path
rules reject traversal, absolute paths, Windows device/stream names, trailing
dots/spaces, and case/Unicode-normalization collisions rather than silently
renaming data. The manifest is limited to 16 MiB.

Backup revalidates file identities and hashes after scanning to detect edits to
earlier files while later files were read. This is still a file-level snapshot,
not a cross-process or cross-volume transaction; stop the application and all
other workspace writers for the whole operation. No userspace scan can prevent
a new edit after that final pass. The archive does not synchronize with the
regular DB/artifact archive. SHA-256 detects accidental corruption; the archive
is neither encrypted nor authenticated. Restore only trusted archives: it
rejects more than 100,000 entries, a ZIP central directory above 32 MiB, or
100 GiB of uncompressed regular-file data. Central-directory limits are checked
before ZIP entry allocation and total data is checked before staging and while
streaming. Direct Python backup without `--quiesce-compose` is for independently
quiesced sources; it does not stop or verify any application writer.
Protect it with the same access controls as the workspace and keep a trusted copy. Linux behavior
is covered by offline tests; Windows and its filesystem metadata behavior require
an operator restore drill before use. Test restoration on a separate host before
relying on a backup. Do not run `docker compose down --volumes` unless
intentionally destroying all Council, Runner, Caddy, and Prometheus data; it does
not remove the external workspace directory or certificate/key files.
