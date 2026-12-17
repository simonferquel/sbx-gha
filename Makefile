VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -X main.version=$(VERSION) -X main.commit=$(COMMIT)

.DEFAULT_GOAL := verify
.PHONY: build vet test lint docs verify kit-builder kits kits-validate kits-smoke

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

KITS         := runner
KIT_BUILDER  ?= kit-builder
KIT_PLATFORM ?=
KIT_TCK      ?= kit-tck
KIT_OUT      := bin/kits

kit-builder:
	docker buildx inspect $(KIT_BUILDER) >/dev/null 2>&1 || \
		docker buildx create --name $(KIT_BUILDER) --driver docker-container --bootstrap

kits: kit-builder
	$(foreach kit,$(KITS),docker buildx build --builder $(KIT_BUILDER) kits/$(kit) \
		-f kits/$(kit)/$(kit).yaml -t sbx-gha-$(kit):dev \
		$(if $(KIT_PLATFORM),--platform $(KIT_PLATFORM)) \
		--output type=oci,dest=$(KIT_OUT)/$(kit),tar=false &&) true

kits-validate:
	$(foreach kit,$(KITS),$(KIT_TCK) validate --layout $(KIT_OUT)/$(kit) dev &&) true

kits-smoke: kit-builder
	docker buildx build --builder $(KIT_BUILDER) kits/runner \
		-f kits/runner/runner.yaml -t sbx-gha-runner:dev --load
	kits/smoke-test.sh sbx-gha-runner:dev
