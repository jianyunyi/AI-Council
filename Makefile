.PHONY: test test-race vet test-load generate-runner-rpc

PROTOC ?= protoc

test:
	go test ./...

test-race:
	go test -race ./...

vet:
	go vet ./...

# P10.1: Part B invariants under load. Run with -race; scale up for nightly runs.
test-load:
	AICOUNCIL_LOAD_SCALE=$${AICOUNCIL_LOAD_SCALE:-1} go test -race -count=1 -run 'TestLoad' -timeout 15m ./internal/app/group/

# Regenerate the checked-in Runner bindings from the canonical proto source.
# Requires protoc v5.29.3, protoc-gen-go v1.36.11, and
# protoc-gen-go-grpc v1.6.2 on PATH (matching the generated-file headers).
generate-runner-rpc:
	$(PROTOC) -I . --go_out=. --go_opt=module=github.com/aicouncil/aicouncil --go-grpc_out=. --go-grpc_opt=module=github.com/aicouncil/aicouncil proto/runner/v1/runner.proto
