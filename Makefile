VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build web go test run

all: build

web:
	cd web && npm ci && npm run build

go:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/upstreamr ./cmd/upstreamr

build: web go

test:
	go vet ./...
	go test ./...
	cd web && npm run lint

run: go
	UPSTREAMR_DEV=1 ./bin/upstreamr serve -config $${CONFIG:-upstreamr.yaml}
