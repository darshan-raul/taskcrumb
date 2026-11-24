#!/usr/bin/env bash
# Remove Task Crumb. Your data (tasks DB + backups) is kept unless you pass --purge.
set -euo pipefail

APP=taskcrumb
DATA_HOME="${XDG_DATA_HOME:-$HOME/.local/share}"
BASE="$DATA_HOME/$APP"
UNIT="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/$APP.service"

systemctl --user disable --now "$APP.service" 2>/dev/null || true
rm -f "$UNIT"
systemctl --user daemon-reload 2>/dev/null || true

rm -f "$DATA_HOME/applications/$APP.desktop"
find "$DATA_HOME/icons/hicolor" -name "$APP.png" -delete 2>/dev/null || true
rm -f "$DATA_HOME/icons/hicolor/scalable/apps/$APP.svg"
command -v update-desktop-database >/dev/null && update-desktop-database -q "$DATA_HOME/applications" 2>/dev/null || true

rm -rf "$BASE/app" "$BASE/browser-profile"

if [[ "${1:-}" == "--purge" ]]; then
  read -r -p "Permanently delete ALL tasks and backups in $BASE/data? Type 'delete' to confirm: " answer
  if [[ "$answer" == "delete" ]]; then
    rm -rf "$BASE"
    echo "Purged $BASE"
  else
    echo "Kept $BASE/data"
  fi
else
  echo "Task Crumb removed. Data and backups were kept."
fi
