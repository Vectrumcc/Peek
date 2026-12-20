VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X github.com/johannSo/ai-head/internal/version.Version=$(VERSION)

.PHONY: test web build dev docker

test:
	go test ./...

web:
	cd web && bun install && bun run build
	touch web/dist/.gitkeep

build:
	mkdir -p dist
	for arch in amd64 arm64; do \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -ldflags "$(LDFLAGS)" -o dist/aihead-server-linux-$$arch ./cmd/aihead-server || exit 1; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -ldflags "$(LDFLAGS)" -o dist/aihead-linux-$$arch ./cmd/aihead || exit 1; \
	done

dev:
	go run ./cmd/aihead-server

docker:
	docker compose build --build-arg VERSION=$(VERSION)
