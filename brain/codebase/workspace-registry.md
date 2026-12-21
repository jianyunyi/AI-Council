# Workspace registry

- Council owns user authorization; Runner binds opaque workspace IDs to canonical directories.
- Different IDs must never refer to overlapping parent/child directories, even under the configured Runner root.
- Registration reads mappings and inserts inside one SQLite transaction. Stale WAL snapshots fail closed if another connection writes concurrently.
- Re-registering the same ID/path is idempotent; another path is rejected.
- Startup rejects existing overlapping mappings and reports their IDs. Resolve the ownership conflict operationally; do not delete records automatically.
- Relevant code: `internal/runner/grpc/workspace_registry.go`.
- Regression checks: `go test ./internal/runner/grpc -run '^TestWorkspaceRegistry' -count=1`.
