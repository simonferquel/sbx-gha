VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -X main.version=$(VERSION) -X main.commit=$(COMMIT)

.DEFAULT_GOAL := verify
.PHONY: build vet test lint docs verify

build:
	go build -ldflags "$(LDFLAGS)" -o bin/sbx-gha ./cmd/sbx-gha

vet:
	go vet ./...

test:
	go test -race ./...

lint:
	golangci-lint run

docs:
	go run ./internal/configdoc

verify: build vet test lint
