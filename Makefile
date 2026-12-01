.PHONY: test-realtime build test vet unit integration clean tidy fmt web web-test docs-check

GO ?= go
BIN := bin

build: web
	mkdir -p $(BIN)
	$(GO) build -o $(BIN)/redline ./cmd/redline
	$(GO) build -o $(BIN)/rl-lb   ./cmd/rl-lb
	$(GO) build -o $(BIN)/rl-load ./cmd/rl-load

web:
	pnpm --prefix web install --prefer-offline
	pnpm --prefix web build

web-test:
	pnpm --prefix web test

test: vet unit

unit:
	$(GO) test -short ./... -count=1 -timeout=600s

integration:
	$(GO) test -tags=integration ./... -count=1 -timeout=600s

vet:
	$(GO) vet ./...

docs-check:
	$(GO) run ./tools/numcheck

fmt:
	$(GO) fmt ./...

tidy:
	$(GO) mod tidy

clean:
	rm -rf $(BIN)

# Real-time tests (load generator lag, live check, MCP end to end). Run on a quiet host (load avg under ~8).
test-realtime:
	$(GO) test ./cmd/... -count=1 -timeout=900s
