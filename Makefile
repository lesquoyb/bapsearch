VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
CONFIG  ?= bapsearch.toml

.PHONY: build ui ui-test test test-race vet check run

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/bapsearch ./cmd/bapsearch

# The web interface: built with Node into internal/ui/dist, which is
# committed and embedded, so building the Go binary needs no Node.
ui:
	cd web && npm ci && npm run build

ui-test:
	cd web && npm test

test:
	go test ./...

test-race:
	go test -race ./...

vet:
	go vet ./...

# Verify the model servers declared in $(CONFIG).
check: build
	./bin/bapsearch check -config $(CONFIG)

run: build
	./bin/bapsearch serve -config $(CONFIG)
