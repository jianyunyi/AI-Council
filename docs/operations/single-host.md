# Single-host backup and restore

## Host setup and lifecycle

Use Docker Desktop with Linux containers on Windows, or Docker Engine plus the Compose v2 plugin on Linux. DNS for the chosen public hostname must resolve to the host before starting Caddy; ports 80 and 443 must reach it. Permit inbound TCP 80/443 only. Do not publish Council, Runner, Prometheus, or Grafana ports. Compose keeps monitoring on the private app network.

Create a private `deploy/.env` from `deploy/.env.example`; do not check it in or paste its contents into logs. Generate independent random bootstrap password, Runner token, and 64-hex backup key. Set `PUBLIC_BASE_URL` to the exact HTTPS origin. Set SMTP host, port, and sender (and paired username/password when required) to enable email accounts. OAuth is optional; for each configured GitHub or Google provider, set both client ID and secret and register `https://your-host/api/v1/auth/oauth/<provider>/callback`. Put certificate and key files in the configured `TLS_CERT_DIRECTORY` (default `deploy/certs`) and set `TLS_CERT` / `TLS_KEY` to their `/certs/...` paths inside Caddy.

Preflight and deploy from the repository root with PowerShell 7 on either host OS:

```powershell
pwsh -File deploy/preflight.ps1
pwsh -File deploy/deploy.ps1
```

The deploy command tags application images with the current Git SHA by default. An explicit immutable tag can be passed with `-ReleaseTag`. It backs up a running prior Council deployment, pulls only Caddy and Prometheus, builds app images, activates Compose, checks Runner, Council, and Web container health plus public HTTPS `/healthz` and `/` routes, and records the release in `.data/deployments`. Failed first installs stop containers while preserving named volumes. Failed upgrades attempt to restore the prior recorded tag and verify health before reporting rollback success.

To roll back, use the recorded release tag after confirming all three local app images are available: `pwsh -File deploy/rollback.ps1 -ReleaseTag <tag>`. The command verifies Runner, Council, and Web container health plus the public HTTPS health and home routes before updating the active manifest. To stop services without deleting data, run `docker compose --env-file deploy/.env -f deploy/docker-compose.yml down`; do not add `-v`. Windows Docker Desktop bind mount paths must be shared with Docker; on Linux ensure the deployment user can access certificate, workspace, and backup directories. Keep firewall rules and DNS aligned when moving hosts.

## Council SQLite instance ownership

Keep Council replicas at **one**, with its SQLite database on a local filesystem; do not use network filesystems. Before opening SQLite or starting migrations, reconciliation, or workers, `council-server` acquires an advisory lock on the actual database file inode for its lifetime. A second holder is rejected, including through a symlink or hard-link alias. Linux, macOS, and Windows are supported; other operating systems fail closed. Use an ordinary database file path: SQLite URI/query DSNs are rejected because lock ownership cannot be resolved unambiguously. Exact `:memory:` is private, non-shared storage and needs no file lock.

This is a single-instance guard for local SQLite, not multi-instance or HA support. Persistent Council task lifecycle writes compare and increment a database row version, including transactional approval grant/consume and rejection; `/api/v1/tasks/:id/start` now commits an `ANALYZING` claim (and any resolved Council configuration snapshot) before provider calls, so only the CAS winner proceeds. Analyze/Deliberate errors, including request-context cancellation, move an active claim to `FAILED`; a concurrent `CANCELLED` or other terminal state wins. A process crash can leave `ANALYZING` or a later active stage persisted. Startup deliberately does not retry it, because the provider may already have charged; there is no automatic safe recovery path, so operators must resolve such tasks explicitly before retrying. Task detail and workspace GET/list paths still depend on per-process caches, and task/workspace ID counters are process-local; insert-only task persistence prevents overwrites but an unsupported second API instance may receive allocation failures or stale reads. Workspace allocation/cache authority, group worker lease fencing, durable SSE fanout, and atomic artifact publication/reconciliation also remain incomplete. The lock prevents cooperating Council server processes from sharing the database concurrently and remains required. Do not unlink, replace, or restore the database file while Council is running; stop it first.

## Runner workspace and command safety

Runner defaults to **shared mode**, which continues to deny `ReadWorkspaceContext` and new approved plans containing patches, commands, or verification commands with `FailedPrecondition`. Execution denial happens before runtime workspace/path resolution, approval nonce consumption, or execution side effects. An exact authenticated retry of an already-completed execution can still retrieve its saved result. A generic `--allow-command-execution` flag alone does not enable workspace access or commands in shared mode.

Registered workspace registration/resolution, context traversal, metadata detection, patch reads/writes, temporary files, and rollback now use pinned `os.Root` directory handles on Linux, Darwin, and FreeBSD. Every traversed component is opened relative to its pinned parent and checked with `Lstat`/`SameFile`; file reads similarly verify the opened regular file before reading. A renamed/replaced namespace is refused on subsequent resolution, while already-issued handles retain their original directory. Rollback retains the same parent handle as the initial write. Service close waits for active RPCs, then closes its registry and directory handles.

Cooperating Runner processes take shared advisory locks on each ancestor directory and an exclusive lock on the workspace root. This coordinates nested roots opened through independent Runner databases on the same local filesystem while allowing sibling workspaces to proceed. The locks are not a sandbox and do not stop editors or other writers that ignore them. Conditional rollback checks reduce accidental overwrites, but a non-cooperating writer can still race the final name-based rename or removal; treat such writers as an operational trust boundary.

Windows Runner capability access fails closed at construction in this slice: NTFS short aliases and alternate spellings have not been proven to preserve sensitive-file and `.git` filtering. Windows builds are compile-only verification, not native validation. JS, Plan 9, and other unreviewed platforms also fail closed; some `os.Root` implementations do not pin directories or guarantee race-safe confinement. Native Darwin/FreeBSD testing remains required. Directory handles do not isolate hardlinks, privileged bind mounts, device namespaces, or filesystem boundaries; workspace filesystem provisioning remains trusted.

Registration and description retain their existing path and namespace validation, but shared mode does not probe `.git`, `go.mod`, or `package.json`. Responses conservatively report `Dirty=true`, `IsGit=false` (not detected), and no detected stacks; they do not certify a clean workspace.

For trusted **local single-user** use only, `--trusted-single-user` explicitly permits context reads and patch execution through the supported capability API. This is a user-trust exception, **not a sandbox**. Command and verification execution additionally require `--allow-command-execution`; both flags must be on. Commands use a pathname `cmd.Dir` and run with the host authority of the Runner process; they are unconfined and can access outside the workspace. Do not enable trusted mode for unrelated tenants or untrusted workspaces. Approval signatures remain required. Trusted metadata reads avoid `git status`, which can execute repository-controlled hooks or filters, and conservatively report Git workspaces as dirty.

The desktop app always passes `--trusted-single-user` to its private child Runner to preserve local context/patch behavior on supported platforms. Windows desktop Runner startup is blocked by the capability limit above. Commands remain disabled unless the local operator explicitly sets `AI_COUNCIL_ALLOW_COMMAND_EXECUTION=1` before starting the desktop app, which additionally passes `--allow-command-execution`. This opt-in is not a per-workspace isolation mechanism. Compose passes neither trust exception nor command opt-in, so shared workspace reads and execution remain blocked. OS command sandboxing remains unfinished.

On POSIX platforms with process-group support, each command runs in its own group; Runner terminates remaining group members after the direct command exits and when its context is cancelled. This prevents ordinary background descendants from continuing through rollback, but it is lifecycle cleanup, not a sandbox: a command that deliberately detaches or changes process groups can escape. Other platforms currently have only direct-process cancellation; native process-tree management and runtime verification remain outstanding.

## Runner workspaces and sharing

Compose mounts the host directory selected by `WORKSPACE_DIRECTORY` into Runner at `/workspace`. The default is `../workspaces` relative to the Compose project directory. Create the directory and place or clone repositories inside it before registering them in the web UI. For example, if the host directory is `F:\AI-council\workspaces`, clone a repository into `F:\AI-council\workspaces\team-a\service` and register `team-a/service` in the UI. The UI accepts Runner-relative paths only; absolute paths and paths outside the configured root are rejected.

Each registered workspace must have a disjoint directory tree: Runner rejects a root that is the same as, inside, or contains another registered root, including when registrations race. Trusted local mode retains context reads and patch-only writes even with commands disabled; shared mode blocks those operations. Register the outer project once rather than registering nested projects as separate workspaces; do not treat this path check as an OS sandbox for mutually untrusted tenants.

In the RBAC-protected multi-user server, any authenticated user with `workspace:write` can register a workspace beneath their personal Runner namespace. Council stores and sends paths as `users/<lowercase-hex-SHA256-of-internal-user-id>/<root>`; the API's `root` is relative to that user's personal directory. The host operator must provision each user's directory beneath `WORKSPACE_DIRECTORY/users/<lowercase-hex-SHA256-of-internal-user-id>/` and place repositories below it before users register them. The namespace hash is based on the stable internal RBAC user ID, not the public subject. The Runner continues to reject overlapping workspace roots. The local desktop API has no multi-user RBAC identity and keeps direct Runner-relative path registration for single-user use.

On an existing deployment that used a Docker named volume for workspace data, set `WORKSPACE_DIRECTORY` to a host directory, stop the Compose stack, and copy the old volume contents into that directory before recreating Runner. Keep the old named volume until the new bind mount has been verified. Existing Council workspace rows are re-registered at startup only when their stored roots are safely inside the configured Runner root; unsafe legacy paths stop Council startup and require an operator to move the repository under the configured root and update the stored path before restarting.

Workspace owners can grant active members `viewer` or `editor` access. Viewers can read tasks, artifacts, and events. Editors can also create tasks and perform task actions, which still require the normal human approval before execution. Shares do not transfer Provider Keys or task ownership. Revocation blocks subsequent requests and closes an active event stream on its next authorization check; it does not stop a task that is already executing.

Runner keeps workspace ID-to-root registrations in its persistent SQLite database. Council registers a workspace through the authenticated internal gRPC connection before saving it. The Runner service remains on the internal Compose network and rejects every unregistered workspace ID.

The admin CLI creates one authenticated AES-256-GCM archive containing consistent SQLite snapshots of the Council and optional Runner databases, every regular artifact file, and a SHA-256 manifest. The Compose backup includes Runner state. Each database snapshot includes committed WAL data, but the databases and artifacts are captured separately rather than as one application transaction. Quiesce application writers when a common recovery point is required. It refuses to overwrite an archive or restore destination. Restores are extracted into a new isolated directory and are kept only after each included database passes `PRAGMA integrity_check` and every manifest digest matches.

## Configure the archive key

Generate a random 32-byte key once, for example with `openssl rand -hex 32`, and store it in `deploy/.env` as `AICOUNCIL_BACKUP_KEY`. Compose requires it because the admin CLI runs inside the Council service. Keep a separate offline copy in an approved secret manager. Do not store the only key beside the backup archives: losing it makes all archives unrecoverable. Changing the key does not re-encrypt old archives; retain the old key for as long as archives encrypted with it are retained. The CLI accepts the key via environment only and never prints it.

`PROVIDER_KEY_ENCRYPTION_KEY` is a separate external secret and is **not included in the archive**. The Council database retains encrypted Provider profile keys and their AI model records; recovering those saved credentials requires the same Provider Key encryption key that encrypted them. Preserve that key independently in the secret manager and restore it with the deployment configuration before using the recovered profiles. The archive key decrypts the backup container; it does not replace the Provider Key encryption key.

## Create a backup

From the repository root on the host (or a mounted application checkout):

```powershell
powershell -ExecutionPolicy Bypass -File deploy/backup.ps1
```

The script first runs the keyless `aicouncil-admin snapshot` operation inside the running Runner container against its original `/app/.data/runner.db`, including committed data in its WAL. It transfers that self-contained plaintext snapshot through a unique host temporary file into the Council volume, then asks Council to archive it together with `/app/.data/council.db` and `/app/.data/artifacts` from the actual `council-data` volume. Both images must include the current admin CLI. Compose passes the archive key only through the Council service environment. The script copies the encrypted result to a timestamped, uniquely named `.aicb` file under host `.data/backups` and checks cleanup of its generated container and host temporary files on success or failure. A cleanup failure is reported even if the host archive was copied successfully; inspect and remove the reported generated leftovers before retrying. Copy the result to protected off-host storage. Keep a bounded retention window according to the operator's recovery objectives; remove expired archives only after confirming a newer off-host copy exists.

For a standalone local data directory, the CLI can also be called directly:

```powershell
$env:AICOUNCIL_BACKUP_KEY = '<64 hex characters>'
go run ./cmd/aicouncil-admin backup --db .data/council.db --artifacts .data/artifacts --out .data/backups/manual.aicb
```

## Restore drill

The verification script copies the archive into the Council data volume and restores it to a timestamped, isolated `restore-drills` directory. It never writes over the live database or artifact directory:

```powershell
powershell -ExecutionPolicy Bypass -File deploy/restore-verify.ps1 -Archive .data/backups/aicouncil-YYYYMMDD-HHMMSS.aicb
```

After it succeeds, inspect the restored database and artifacts from the `council-data` Docker volume. To recover production, stop the services, preserve the current volume for investigation, then follow a separately reviewed cutover procedure using the verified restore. The verification script deliberately does not replace live data or start services. The drill directory and copied input archive consume space in the named volume and should be removed only after inspection and retention review.

An archive encrypted with a wrong key, modified archive bytes, missing manifest entry, hash mismatch, unsafe path, corrupt database, or pre-existing destination is rejected. Archive payloads are decrypted in memory, so provision enough memory and temporary disk for the compressed archive and restored data sizes.

## Account email

Email registration, verification, and password reset are enabled only when Compose has `SMTP_HOST`, `SMTP_PORT`, and `SMTP_FROM`. The mailer requires SMTP STARTTLS; use the submission port offered by your mail provider (commonly 587). Configure `SMTP_USERNAME` and `SMTP_PASSWORD` together when authentication is required. Keep credentials in the private `deploy/.env`, never in the example file. If SMTP is unset, registration and password reset return unavailable and bootstrap administrator login continues to work.

New email accounts cannot log in before verification. Reset tokens expire after one hour, verification tokens after 24 hours; both are one-time and stored in SQLite only as SHA-256 hashes. Password reset revokes all existing sessions for that account. Existing resources without an owner are assigned to the configured bootstrap administrator during startup. Council will refuse startup if such resources exist but no bootstrap subject is available, so establish the administrator before upgrading.

## Per-user model credentials and OAuth

To enable the browser Provider page, set `PROVIDER_KEY_ENCRYPTION_KEY` in the private `deploy/.env` to an independently generated 32-byte key encoded as 64 hex characters (for example, `openssl rand -hex 32`). Keep this value stable and store an offline copy: provider keys in SQLite are encrypted with AES-256-GCM and bound to their owner and profile metadata, so changing or losing the master key makes them unreadable. This external key is not backed up in the archive; a restored database needs the same key to decrypt its saved Provider profiles. User-supplied provider keys are used for that user's Council tasks; if the account has no saved keys, the server falls back to configured deployment provider keys. Provider management requires RBAC to be enabled.

GitHub and Google sign-in are optional. Configure `PUBLIC_BASE_URL` as the public HTTPS origin, then set a complete client ID and secret pair for at least one provider. Register its callback as `{PUBLIC_BASE_URL}/api/v1/auth/oauth/{github|google}/callback`. OAuth flow state, PKCE verifier, and OIDC nonce are single-use and expire after ten minutes. The OAuth client secrets and Provider Key encryption key belong in private deployment secrets, not this file or source control.
