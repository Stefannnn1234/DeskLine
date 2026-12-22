#!/bin/bash
# Removes DeskLine, its settings and its Google sign-in. Leaves Chrome installed.
set -euo pipefail
[ "$(id -u)" = 0 ] || { echo "Please run it with sudo." >&2; exit 1; }
systemctl disable --now deskline 2>/dev/null || true
rm -f /etc/systemd/system/deskline.service /etc/opt/chrome/policies/managed/deskline.json
systemctl daemon-reload
rm -rf /opt/deskline /var/lib/deskline
id deskline >/dev/null 2>&1 && userdel deskline || true
echo "DeskLine is removed."
