# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

Task Crumb is a fully local ADHD kanban board: a Go binary that embeds a SQLite database engine and a vanilla-JS web UI, served on `127.0.0.1:47321`. It opens a native desktop webview window. `README.md` covers features, keyboard shortcuts, install and the security model. Only the Linux x64 build has been run natively; the other five release archives are cross-built and untested on their OS.

## Commands

```bash
CGO_ENABLED=0 go build -o taskcrumb .           # build (no C toolchain; SQLite runs as WASM via wazero)
CGO_ENABLED=0 go test -v ./...                   # run Go unit and HTTP/SSE integration tests
TASKCRUMB_DB=:memory: ./taskcrumb --no-browser   # dev run: throwaway DB, no window, no backups
./taskcrumb add -q -s "step" "Task title"        # CLI quick-capture (posts to running server or writes DB)
./taskcrumb mcp                                  # stdio MCP server for coding agents
python3 scripts/release.py 3.1.0                 # cross-build 6 archives (linux/windows/darwin × amd64/arm64) + SHA256SUMS into dist/
python3 scripts/make_icons.py static/icons       # regenerate PNG icons (needs Pillow)
scripts/install.sh [prebuilt-binary]             # Linux: install as systemd --user service taskcrumb.service
```

Run `CGO_ENABLED=0 go test -v ./...` to verify Go backend, migration, SSE, CLI, and MCP changes (the suite uses `:memory:` SQLite and `httptest`).

Useful flags are `--no-browser`, `--version`, `--view timer|mindful`, and `--window-url URL` (internal). Configure with `TASKCRUMB_{PORT,HOST,DATA_DIR,DB,BACKUP_DIR,BACKUP_KEEP,VERBOSE}`. `TASKCRUMB_PORT=0` gives an ephemeral port.

## Architecture

**Schema:** `schema/1.sql`, `schema/2.sql`, and `schema/3.sql` are embedded and applied in order; `PRAGMA user_version` is the schema version (currently 3) and must match `schemaVersion` in `store.go`. Add a change as a new `schema/N.sql` and bump `schemaVersion`. Opening a DB with an older version takes a `pre-migrate` backup first.

**Go package (single `main` package):**
- `main.go`: config/env resolution, the HTTP handler (route table via `api(method, route, status, fn)` plus `/api/history` and SSE `/api/events`), Host/Origin/`X-Task-Crumb` header checks, CSP, and process lifecycle. `run()` binds the port *before* opening the DB, takes an flock on `<db>.lock`, starts the backup loop, and spawns the desktop window. If the port is taken by a server for the same DB file, it just opens another window.
- `events.go`: `eventHub` SSE pub/sub notifying connected windows on board mutations.
- `cli.go`: `taskcrumb add` quick-capture subcommand (posts to a running server for the same DB or opens the locked SQLite file directly).
- `mcp.go`: `taskcrumb mcp` stdio JSON-RPC 2.0 MCP server (exposes board, focus, capture, micro-step breakdown, review, and history tools; proxies to a running server for SSE live sync or opens the locked DB).
- `store.go`: one serialized SQLite connection (`store` embeds `*sqlite.Conn` + `sync.Mutex`), migrations, and helpers (`query`, `exec`, `one`, `tx`, `place`, `bumpFocus`, `rank`). Error handling uses panic/recover: `check(err)` panics with `operationFailure` and `capture(&err)` recovers at transaction/request boundaries. Store methods therefore return values, not errors. Use `check()` rather than threading errors through.
- `board.go`: domain operations behind each route, such as create, move (enforces a single In Flight task and spawns next recurring routine instances), surface, steps, review, history, time logs and settings. Each non-GET handler runs inside `s.tx` under the store mutex.
- `data.go`: backups (`VACUUM INTO` to a temp file, verify, publish, prune), the hourly backup loop, merge-import of `.sqlite` exports, and the read-only SQL console (500-row cap).
- `window_{linux,darwin,windows}.go`: `showWindow()` per OS. Linux and macOS load GTK/WebKitGTK and AppKit/WebKit at runtime via `purego`, with no cgo. Windows uses `go-webview2`. The window runs in a **child process** (`--window-url`) so the native event loop owns its main OS thread.

**Frontend:** `static/` is embedded with `//go:embed static`. `app.js` is a single vanilla-JS file that renders client-side from the JSON API, and every write sends the `X-Task-Crumb: 1` header. `sw.js` caches the app shell but never `/api/*`. Bump `CACHE` in `sw.js` when the shell asset list changes. The strict CSP forbids inline scripts and external origins, so assets (fonts, icons) must be vendored in `static/`.

**Versioning:** `var version` in `main.go` is the default. `release.py` overrides it with `-ldflags "-X main.version=…"`.

## Constraints

- Keep the origin stable (`127.0.0.1:47321`). Timer state, notification permission and the service worker are tied to that browser origin.
- Timestamps are UTC millisecond ISO strings (`timestamp()` in `store.go`). Soft-deleted tasks are purged after 30 days on startup.

## Non-source files in the tree

- `dist/` holds release build output (gitignored).
