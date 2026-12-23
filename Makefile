VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
BINARY  := naozhi
MAIN    := ./cmd/naozhi/

# Without -trimpath a package's directory is part of its build cache key, so
# each new worktree compiles the repository again and leaves its own copy in
# GOCACHE. With it, worktrees share one.
GOFLAGS ?= -trimpath
export GOFLAGS

.PHONY: build vet test lint lint-gofmt prepush deploy release clean release-gate

build:
	CGO_ENABLED=0 go build -trimpath -ldflags='$(LDFLAGS)' -o bin/$(BINARY) $(MAIN)

deploy: build
	sudo systemctl restart naozhi
	@sleep 1
	@sudo systemctl is-active --quiet naozhi && echo "✓ naozhi deployed ($(VERSION))" || (echo "✗ naozhi failed to start"; sudo journalctl -u naozhi --no-pager -n 10; exit 1)

vet:
	go vet ./...

# Static analysis. Install: go install honnef.co/go/tools/cmd/staticcheck@latest
lint:
	staticcheck ./...

# CI entry point for staticcheck. Pinned version so a new staticcheck release
# cannot turn a green PR red without a deliberate bump here. Wired into
# .github/workflows/ci.yml as a fail-mode job — the backlog is at 0, so keep it
# there. Suppress a finding only where the flagged pattern IS the behaviour
# under test, with `//lint:ignore <CHECK> <reason>` (`//nolint` does NOT work).
lint-staticcheck:
	go run honnef.co/go/tools/cmd/staticcheck@2025.1.1 ./...

# gofmt gate. `gofmt -l` exits 0 even when it lists unformatted files, so the
# file list has to be turned into the failure signal explicitly. Uses the
# toolchain's own gofmt (go.mod pins the version, and CI resolves Go via
# go-version-file) so local and CI agree on the formatting rules.
lint-gofmt:
	@out="$$(gofmt -l . 2>/dev/null)"; \
	if [ -n "$$out" ]; then \
		echo "gofmt found unformatted files:"; \
		echo "$$out"; \
		echo "run: gofmt -w $$(echo $$out | tr '\n' ' ')"; \
		exit 1; \
	fi; \
	echo "gofmt: clean"

test:
	go test -race ./...

# What to run before a push; `make test` then runs beside CI.
prepush: vet lint-gofmt
	go build ./...

# Cross-compile all supported platforms. Windows omitted: internal/shim
# depends on POSIX-only syscalls (Kill, Setsid) not present on windows/*.
release: clean
	@mkdir -p dist
	@for target in \
		linux/amd64 linux/arm64 \
		darwin/amd64 darwin/arm64; do \
		GOOS=$${target%/*} GOARCH=$${target#*/}; \
		OUT="dist/$(BINARY)-$$GOOS-$$GOARCH"; \
		echo "Building $$OUT"; \
		CGO_ENABLED=0 GOOS=$$GOOS GOARCH=$$GOARCH \
			go build -trimpath -ldflags='$(LDFLAGS)' -o "$$OUT" $(MAIN); \
	done
	@cd dist && sha256sum naozhi-* > checksums.txt
	@echo "Done. Artifacts in dist/"

# Post-deploy screenshot gate. Boots a throwaway dashboard-only instance from a
# freshly built binary, drives every top-level view with Playwright, and asserts
# render + zero-console-error per view. Non-zero exit blocks release. This is the
# CI-equivalent gate runnable locally without a systemd deployment.
# Playwright deps: (cd test/e2e && npm install)
release-gate: build
	NAOZHI_GATE_BIN=bin/$(BINARY) ./scripts/gate-instance.sh

clean:
	rm -rf dist/
