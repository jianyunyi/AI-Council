# Windows verification

- Use project-local GOCACHE/GOMODCACHE when the sandbox cannot write the default user Go cache.
- Windows desktop secret-store tests call DPAPI. Sandboxed runs may fail with "The system cannot find the file specified" while the same tests pass outside the sandbox.
- Verify this distinction explicitly; do not disable DPAPI or weaken tests to accommodate sandbox access.
- The project caches pnpm 9.15.0 under `.tmp-corepack/v1/pnpm/9.15.0/bin/pnpm.cjs` in this workspace; use the installed launcher if pnpm is absent from PATH.
- Playwright is configured for Edge on Windows. Browser and Go subprocess permissions may require an approved external run.
- Docker Compose config validation works without the daemon. Image/runtime acceptance requires a running Docker daemon.
- Race tests require CGO and a C compiler; a normal Go test pass does not establish race safety.
- This host has Ubuntu on WSL2 with Go 1.26. If native Windows reports `CGO_ENABLED=0`, run the project race scope from `/mnt/f/AI-council` with `wsl -d Ubuntu -- bash -lc 'cd /mnt/f/AI-council && go test -race -p 2 ./internal/runner/... ./internal/transport/... ./internal/council/... ./internal/provider/... ./internal/e2e ./cmd/council-server -count=1'`.
