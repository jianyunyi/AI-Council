# Approved execution recovery

Council stores the exact Runner HMAC signature, expiry and one-time nonce with
its task, atomically with the approval record. A Council restart does not issue
new credentials. Retrying an `EXECUTING` task uses the same request ID
(`<task ID>:<plan version>`) and the original signed plan and credentials. Keep
the signing key stable across restarts; key rotation can make old approvals
unverifiable. Signatures and nonces are internal fields, not task API output.

Runner verifies the HMAC before looking up a result, and binds the request ID to
that signature. It atomically reserves the request and consumes the nonce before
applying patches or starting commands. An exact retry returns the saved result
without repeating effects; a different request ID cannot reuse the nonce. An
expired signature may retrieve its own completed result but cannot start a new
execution. If Council crashed before Runner received an already expired request,
recovery fails closed rather than extending the approval or signing it again.

If Council already persisted a successful Runner receipt in `VERIFYING` before
crashing, retrying completes Council state locally without calling Runner. A
missing, failed or mismatched receipt requires reconciliation and cannot execute.

Runner enforces one live instance per SQLite database before startup recovery.
It holds an OS lock on the database for its lifetime (Unix flock; Windows
LockFileEx in a separate byte range) using the existing x/sys dependency.
A second instance fails startup without rewriting the active instance's running
records. The kernel releases the lock after a crash; a normal Close waits for
active RPCs before releasing it and rejects subsequent calls. Keep the database
on a local filesystem with reliable OS locking, and never replace/unlink the
database beneath a running Runner. Stop it before replacing it. On startup, a persisted
running request is completed as `FAILED` / `runner_interrupted`. This means the
outcome is uncertain: some patches, commands or external side effects may already
have happened. Runner never reruns that request automatically. Stop execution,
inspect the workspace and any external systems, reconcile the outcome, and
obtain a new reviewed plan and approval for further work. A crash does not imply
that changes were rolled back. Do not delete execution or nonce records to retry.

The added SQLite columns are additive. Existing tasks and execution rows are
preserved. Old approvals without persisted credentials, and old execution rows
without a request binding, are not automatically reconstructed or re-signed;
they fail closed and require operator reconciliation. Back up Council and Runner
databases together while stopped. Restoring an older Runner database can erase
nonce/idempotency history: never resume uncertain executions from a rolled-back
Runner database without reconciling all possible side effects first.
