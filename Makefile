# On an exact tag vX.Y.Z the version is X.Y.Z; any other commit is a dev build
# (0.0.0-dev+<sha>) that never offers or takes CLI self-updates.
VERSION ?= $(shell t=$$(git describe --tags --exact-match 2>/dev/null) && expr "$$t" : 'v\{0,1\}\(.*\)' || echo "0.0.0-dev+$$(git rev-parse --short HEAD 2>/dev/null || echo unknown)")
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

# Without AIHEAD_CLIPROXY_URL the AI sidecar is unconfigured (/v1 answers 503).
# To try it locally, run a cliproxy container and set AIHEAD_CLIPROXY_URL and AIHEAD_CLIPROXY_DIR.
dev:
	go run ./cmd/aihead-server

docker:
	docker compose build --build-arg VERSION=$(VERSION)
