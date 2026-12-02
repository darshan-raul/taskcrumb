set shell := ["bash", "-euo", "pipefail", "-c"]

# List available recipes
default:
    @just --list

# Build the zero-CGO binary
build:
    CGO_ENABLED=0 go build -trimpath -o taskcrumb .

# Run all Go tests (uncached)
test:
    CGO_ENABLED=0 go test -v -count=1 ./...

# Run go vet
vet:
    CGO_ENABLED=0 go vet ./...

# Run vet and tests
check: vet test

# Build and run with a throwaway in-memory DB (no desktop window)
dev: build
    TASKCRUMB_DB=:memory: ./taskcrumb --no-browser

# Build and launch the desktop window
run: build
    ./taskcrumb

# Quick-capture a task via CLI (e.g. just add -q "Pay bill")
add *args:
    ./taskcrumb add {{args}}

# Smoke-test the stdio MCP server against an in-memory DB
mcp-smoke: build
    printf '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}\n{"jsonrpc":"2.0","id":2,"method":"tools/list"}\n' \
      | TASKCRUMB_DB=:memory: ./taskcrumb mcp

# Preview the GitHub Pages landing page locally
docs port="8080":
    @echo "Serving docs/ at http://127.0.0.1:{{port}}/"
    python3 -m http.server {{port}} --directory docs

# Regenerate PNG icons from static/icons/icon.svg (requires Pillow)
icons:
    python3 scripts/make_icons.py static/icons

# Install binary + systemd user service on Linux
install:
    scripts/install.sh

# Uninstall the Linux systemd user service (keeps data and backups)
uninstall:
    scripts/uninstall.sh

# Cross-build all 6 release archives + SHA256SUMS locally into dist/
release-build version: check
    ver="{{version}}"; ver="${ver#v}"; \
    python3 scripts/release.py "$ver"

# Verify clean tree, run checks, tag v<version>, and push to trigger GitHub Release
release version: check
    ver="{{version}}"; ver="${ver#v}"; \
    if [[ ! "$ver" =~ ^[0-9]+\.[0-9]+\.[0-9]+([-+.][A-Za-z0-9.+-]+)?$ ]]; then \
      echo "error: version must be semantic (e.g. 3.2.0), got '{{version}}'" >&2; exit 1; \
    fi; \
    if [[ -n "$(git status --porcelain)" ]]; then \
      echo "error: working tree is dirty — commit or stash changes before releasing" >&2; exit 1; \
    fi; \
    if git rev-parse -q --verify "refs/tags/v$ver" >/dev/null; then \
      echo "error: tag v$ver already exists" >&2; exit 1; \
    fi; \
    git tag -a "v$ver" -m "Release v$ver"; \
    git push origin main "v$ver"

# Remove build and release artifacts
clean:
    rm -rf taskcrumb dist
