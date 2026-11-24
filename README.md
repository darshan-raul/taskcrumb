# Task Crumb

An opinionated, fully local ADHD task board. It answers *how do I start?*, not just *what do I have to do?*

![Task Crumb board with Quick Wins, Brain Dump, Next, In Flight and Dopamine Pile columns](docs/board.png)

- **One task in flight.** Moving a sticky into *In Flight* bumps the previous one back to the top of *Next*.
- **Every task has a 2-minute doorknob.** The first unchecked micro-step is the thing you start with. Stuck? *Shrink* inserts a tinier step in front of it.
- **Flip timer per micro-step.** Press ▶ on any step to get a big flip clock that ticks. When time is up you choose *✓ Step done*, *+5m*, or *guilt-free break*. Finishing a step offers to start the next one.
- **⚡ Quick Wins strip.** A separate bucket above the board for tasks that take 10 minutes or less *in total*: the ones that rot in oblivion because they never feel urgent. They **never drift to Someday**. Instead they get louder as they wait (amber after 2 days, a pulsing 🔥 after 4), and the strip tells you how long you've been carrying them. **⚡ Blitz** (`B`) starts the oldest one on a 5-minute timer; *✓ Done* banks it and offers the next-oldest. Capture one with the **⚡ ≤10m** toggle or `Shift+Enter`.
- **Mindful clock.** A big flip clock of the current time, with a soft re-orientation chime every N minutes. It helps with time blindness.
- **Someday drawer.** Brain-dump items you haven't touched for 7 days drift into Someday, so the inbox doesn't turn into a guilt pile.
- **Dopamine stats.** Shows a streak, tasks done today and this week, steps done today, and time focused today. *Archive* hides done stickies but keeps them in history.
- **Undo everything.** Delete, archive, move, trim and step changes all show an Undo toast, and `Ctrl+Z` / `U` also undo.
- **Your data is a real SQLite file on disk.** It gets daily `VACUUM INTO` backups (the last 14 are kept), plus a backup before every import.

## Run on Linux, Windows or macOS

Extract the archive for your operating system and processor. On Linux run
`./taskcrumb`, on Windows double-click `taskcrumb.exe`, and on macOS open
**Task Crumb.app**. Each opens a standalone desktop window. Closing the initial
window stops its local server. When launched from the Linux service shortcut,
the service keeps running after you close the window.

| Desktop | Window runtime |
| --- | --- |
| Linux | GTK 3 and WebKitGTK 4.1 or 4.0. On Debian/Ubuntu install `libwebkit2gtk-4.1-0`, on Fedora `webkit2gtk4.1`, or on Arch/Manjaro `webkit2gtk-4.1`. Requires a graphical session. |
| Windows | Microsoft Edge WebView2 Evergreen Runtime. Install it if the launcher reports that it is missing. |
| macOS | The system AppKit and WebKit frameworks. This local build is unsigned for distribution and has not been notarized. |

| OS | Default data directory |
| --- | --- |
| Linux | `$XDG_DATA_HOME/taskcrumb/data` or `~/.local/share/taskcrumb/data` |
| Windows | `%LOCALAPPDATA%\Task Crumb\data` |
| macOS | `~/Library/Application Support/Task Crumb/data` |

The executable includes SQLite and the full web interface. You can move or
replace the executable and reopen the same data. The server and interface work
offline after the window runtime is installed. Desktop and browser views use
the same SQLite board. Each keeps its own active timer, browser permissions,
and Someday drawer preference. Finish an existing browser timer in its
original window. Use `--no-browser` to run just the local service and open
`http://127.0.0.1:47321/` manually if desired.

### Install a Linux user service

```bash
scripts/install.sh                     # build with Go and install
scripts/install.sh /path/to/taskcrumb  # install a prebuilt binary
```

Open **Task Crumb** from Activities or visit the local URL. The installer
enables the per-user systemd service at login and installs the app launcher.
It places the executable in `$XDG_DATA_HOME/taskcrumb/app` (with the same
Linux fallback as the data directory). Stop the service with
`systemctl --user stop taskcrumb` or remove it with `scripts/uninstall.sh`.
The uninstall script keeps the board and backups by default.
Reinstalling first takes a backup through the running service; if you
changed the port, set `TASKCRUMB_PREVIOUS_URL` to the old local URL.

`TASKCRUMB_PORT`, `TASKCRUMB_DATA_DIR`, `TASKCRUMB_DB`, `TASKCRUMB_BACKUP_DIR`
and `TASKCRUMB_BACKUP_KEEP` configure both standalone runs and service installs.
`TASKCRUMB_VERBOSE=1` adds request logs. The standalone binary also accepts
`TASKCRUMB_HOST=::1` for IPv6 loopback and `TASKCRUMB_PORT=0` for an ephemeral port.

### Build and verify

```bash
CGO_ENABLED=0 go build -o taskcrumb .
TASKCRUMB_DB=:memory: ./taskcrumb --no-browser
python3 scripts/release.py 3.1.0
```

The release command produces Linux, Windows and macOS archives for x64 and
ARM64 and writes SHA-256 checksums. Release builds include the
checksum-verified fonts and the generated PNG icons.

## Keyboard

| Key | Action |
|---|---|
| `/` `N` `Ctrl+K` | Capture a task |
| `↑↓←→` / `HJKL` | Select a sticky |
| `Shift+↑↓` | Reorder within its column |
| `1` `2` `3` `4` / `0` | Move to Brain Dump / Next / In Flight / Done / Someday |
| `5` / `Q` | Move to Quick Wins |
| `Shift+Enter` (in capture) | Capture as a Quick Win |
| `B` | Blitz: timer on the oldest Quick Win, then chain to the next |
| `X` | Tick off the current first step |
| `S` / `Enter` | Break down / shrink |
| `T` | Flip timer for the selected sticky's first step |
| `Space` | Start / pause the timer |
| `M` | Mindful clock |
| `Del` | Delete (undoable) |
| `Ctrl+Z` / `U` | Undo |

Inside the timer: `Space` start/pause · `D` step done · `←→` ±1 min · `R` reset · `F` fullscreen · `Tab` switch focus/mindful · `Esc` close (the timer keeps running).

## Data, backups, migration

- Settings ⚙ shows where the DB and backups live, lets you **back up now**, **export** a `.sqlite` file, and **import** one.
- Import **merges** into your board. It accepts Task Crumb `.sqlite` exports.
- `SQL` opens a **read-only** console. Useful queries are preset: events, time per day, done per day.
- Before restoring, note the database path in Settings and run `systemctl --user stop taskcrumb`. Move the current database and any matching `-wal` and `-shm` files to a separate directory. Copy a verified backup to the original database path, then run `systemctl --user start taskcrumb`.

Schema (`PRAGMA user_version` = 2; v2 added the `quick` status. Upgrades take a `pre-migrate` backup first): `tasks`, `micro_steps`, `task_events` (append-only history of every move, step change and archive), `time_logs` (focus and mindful sessions), `settings`.

## Security model

- The server binds `127.0.0.1` only.
- It rejects requests whose `Host` isn't `127.0.0.1`/`localhost` on its port, which blocks DNS rebinding.
- Every write needs an `X-Task-Crumb: 1` header. The server validates `Origin` when the client sends it. The server declines cross-origin preflights.
- A strict CSP is set: no inline scripts and no third-party origins. Nothing is loaded from the internet at runtime. The fonts are embedded with their license notices.
- The user service runs with `UMask=0077`. The executable creates new Unix data directories and database snapshots with owner-only permissions.

## Troubleshooting

```bash
systemctl --user status taskcrumb
journalctl --user -u taskcrumb -f
```

If the board shows *"Can't reach the local server"*, the service isn't running. The page retries on its own.
