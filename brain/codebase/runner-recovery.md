# Runner recovery

- `cmd/workspace-runner` acquires `idempotency.AcquireOwner` before opening SQLite. Windows uses LockFileEx; Unix uses flock. The OS releases ownership on process death.
- The fixed `<database>.owner.lock` file must remain in place. Never delete or replace it while a Runner is live. URI/DSN and in-memory database paths are rejected.
- Ownership follows resolved symlinks. A dangling symlink, a non-regular file or a database with multiple hard links fails startup. Use a stable directory for the database and its lock.
- Only startup under exclusive ownership calls `Store.RecoverInterrupted`. It atomically converts leftover running rows to persisted `FAILED/runner_interrupted`; completed rows remain unchanged.
- Recovery never replays commands, patches or verification. Interrupted execution may have left partial effects; inspect the workspace before starting a new run.
- `Store.Complete` persists before publishing a cached terminal response and returns persistence errors. `ExecuteApprovedPlan` looks up the request ID before resolving the workspace so a moved directory cannot hide a saved result. It checks again after `Begin` to close the Get/Begin race.
- Graceful shutdown drains gRPC before closing the DB and owner. A restarted Council's persisted EXECUTING task converges to FAILED when it receives the recovered Runner result.
- See `internal/runner/idempotency/owner_test.go` for process exclusion/kill coverage and `internal/e2e/interrupted_runner_test.go` for the durable Council/gRPC integration.
