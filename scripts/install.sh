#!/usr/bin/env bash
# Install the Go executable and a per-user systemd service on Linux.
set -euo pipefail

src=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
data_home=${XDG_DATA_HOME:-$HOME/.local/share}
base="$data_home/taskcrumb"
app="$base/app"
data=${TASKCRUMB_DATA_DIR:-$base/data}
backups=${TASKCRUMB_BACKUP_DIR:-$data/backups}
db=${TASKCRUMB_DB:-$data/taskcrumb.db}
port=${TASKCRUMB_PORT:-47321}
keep=${TASKCRUMB_BACKUP_KEEP:-14}
units="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
applications="$data_home/applications"
icons="$data_home/icons/hicolor"
unit="$units/taskcrumb.service"
binary="$app/taskcrumb"
url="http://127.0.0.1:$port"

if [[ ! "$port" =~ ^[1-9][0-9]{0,4}$ ]] || (( port > 65535 )); then
  echo 'TASKCRUMB_PORT must be between 1 and 65535 for service installation' >&2
  exit 1
fi
systemctl --user show-environment >/dev/null
mkdir -p "$app" "$units" "$applications" "$icons/scalable/apps"
stage=$(mktemp -d "$base/.stage.XXXXXX")
cleanup() {
  rm -rf -- "$stage"
}
trap cleanup EXIT

if (( $# == 1 )); then
  install -m 755 -- "$1" "$stage/taskcrumb"
elif (( $# == 0 )); then
  (cd "$src" && CGO_ENABLED=0 go build -trimpath -o "$stage/taskcrumb" .)
else
  echo "Usage: $0 [path-to-taskcrumb-binary]" >&2
  exit 1
fi
version=$("$stage/taskcrumb" --version)
printf 'Installing Task Crumb %s\n' "$version"

if systemctl --user is-active --quiet taskcrumb.service; then
  old_url=${TASKCRUMB_PREVIOUS_URL:-$url}
  curl --noproxy '*' -fsS --max-time 20 -X POST -H 'X-Task-Crumb: 1' "${old_url%/}/api/backup" >/dev/null
fi

# Quote values for systemd and escape its percent specifiers.
unit_quote() {
  local value=$1
  value=${value//\\/\\\\}
  value=${value//\"/\\\"}
  value=${value//%/%%}
  printf '"%s"' "$value"
}
cat > "$stage/taskcrumb.service" <<UNIT
[Unit]
Description=Task Crumb local task tracker

[Service]
Type=simple
ExecStart=$(unit_quote "$binary") --no-browser
Environment=$(unit_quote "TASKCRUMB_HOST=127.0.0.1")
Environment=$(unit_quote "TASKCRUMB_PORT=$port")
Environment=$(unit_quote "TASKCRUMB_DATA_DIR=$data")
Environment=$(unit_quote "TASKCRUMB_DB=$db")
Environment=$(unit_quote "TASKCRUMB_BACKUP_DIR=$backups")
Environment=$(unit_quote "TASKCRUMB_BACKUP_KEEP=$keep")
Environment=$(unit_quote "TASKCRUMB_VERBOSE=${TASKCRUMB_VERBOSE:-0}")
Restart=on-failure
RestartSec=2
NoNewPrivileges=yes
UMask=0077

[Install]
WantedBy=default.target
UNIT
if [[ -f "$unit" ]]; then
  cp -n -- "$unit" "$unit.previous" || true
fi

mv -f -- "$stage/taskcrumb" "$binary"
install -m 644 "$stage/taskcrumb.service" "$unit"
install -m 644 "$src/static/icons/icon.svg" "$icons/scalable/apps/taskcrumb.svg"
for size in 48 128 192 256 512; do
  install -Dm644 "$src/static/icons/icon-$size.png" "$icons/${size}x${size}/apps/taskcrumb.png"
done

mkdir -p "$app/bin"
{
  printf '#!/usr/bin/env bash\nset -euo pipefail\nurl=%q\nbinary=%q\n' "$url/" "$binary"
  cat <<'LAUNCHER'
systemctl --user start taskcrumb.service
for ((tries=0; tries<50; tries++)); do
  if curl --noproxy '*' -fsS --max-time 1 "${url}api/status" >/dev/null 2>&1; then
    exec "$binary" --window-url "$url${1:-}"
  fi
  sleep 0.1
done
echo "Task Crumb did not start. Check journalctl --user -u taskcrumb" >&2
exit 1
LAUNCHER
} > "$app/bin/taskcrumb-go-open"
chmod 755 "$app/bin/taskcrumb-go-open"

launcher="$app/bin/taskcrumb-go-open"
desktop_launcher=${launcher//\\/\\\\\\\\}
desktop_launcher=${desktop_launcher//\"/\\\"}
desktop_launcher=${desktop_launcher//%/%%}
desktop_launcher=${desktop_launcher//\$/\\\$}
desktop_launcher=${desktop_launcher//\`/\\\`}
cat > "$applications/taskcrumb.desktop" <<DESKTOP
[Desktop Entry]
Type=Application
Name=Task Crumb
Comment=Local task board and focus timer
Exec="$desktop_launcher"
Icon=taskcrumb
Terminal=false
Categories=Office;ProjectManagement;
Actions=Mindful;Timer;

[Desktop Action Mindful]
Name=Mindful clock
Exec="$desktop_launcher" "?mindful=1"

[Desktop Action Timer]
Name=Focus timer
Exec="$desktop_launcher" "?timer=1"
DESKTOP

systemctl --user daemon-reload
systemctl --user enable taskcrumb
systemctl --user restart taskcrumb
for ((tries=0; tries<50; tries++)); do
  if status=$(curl --noproxy '*' -fs --max-time 1 "$url/api/status") &&
      [[ "$status" == *\"version\":\""$version"\"* ]] &&
      systemctl --user is-active --quiet taskcrumb.service; then
    printf 'Task Crumb is running at %s/\n' "$url"
    exit 0
  fi
  sleep 0.1
done
journalctl --user -u taskcrumb -n 20 --no-pager >&2
exit 1
