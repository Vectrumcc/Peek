# On an exact tag vX.Y.Z the version is X.Y.Z; any other commit is a dev build
# (0.0.0-dev+<sha>) that never offers or takes CLI self-updates.
VERSION ?= $(shell t=$$(git describe --tags --exact-match 2>/dev/null) && expr "$$t" : 'v\{0,1\}\(.*\)' || echo "0.0.0-dev+$$(git rev-parse --short HEAD 2>/dev/null || echo unknown)")
LDFLAGS := -X github.com/johannSo/Peek/internal/version.Version=$(VERSION)

.PHONY: test web build dev docker

test:
	go test ./...

web:
	cd web && bun install && bun run build
	touch web/dist/.gitkeep

build:
	mkdir -p dist
	for arch in amd64 arm64; do \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -ldflags "$(LDFLAGS)" -o dist/peek-server-linux-$$arch ./cmd/peek-server || exit 1; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -ldflags "$(LDFLAGS)" -o dist/peek-linux-$$arch ./cmd/peek || exit 1; \
	done

# Without PEEK_CLIPROXY_URL the AI sidecar is unconfigured (/v1 answers 503).
# To try it locally, run a cliproxy container and set PEEK_CLIPROXY_URL and PEEK_CLIPROXY_DIR.
dev:
	go run ./cmd/peek-server

docker:
	docker compose build --build-arg VERSION=$(VERSION)
