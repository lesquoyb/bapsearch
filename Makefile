VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
CONFIG  ?= bapsearch.toml

.PHONY: build test test-race vet check run

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/bapsearch ./cmd/bapsearch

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
