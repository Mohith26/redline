.PHONY: build test vet unit integration clean tidy fmt

GO ?= go
BIN := bin

build:
	mkdir -p $(BIN)
	$(GO) build -o $(BIN)/redline ./cmd/redline
	$(GO) build -o $(BIN)/rl-lb   ./cmd/rl-lb
	$(GO) build -o $(BIN)/rl-load ./cmd/rl-load

test: vet unit

unit:
	$(GO) test ./... -count=1 -timeout=180s

integration:
	$(GO) test -tags=integration ./... -count=1 -timeout=600s

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

tidy:
	$(GO) mod tidy

clean:
	rm -rf $(BIN)
