#!/bin/bash
# Installs or updates DeskLine on an Ubuntu or Debian server.
# Run it once. Everything after that happens in the web page.
set -euo pipefail
cd "$(dirname "$0")"

fail() { echo; echo "Stopped: $*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || fail "please run it with sudo: sudo bash install.sh"
[ "$(dpkg --print-architecture 2>/dev/null)" = amd64 ] || fail "DeskLine needs a 64-bit Intel or AMD server running Ubuntu or Debian."
[ -f deskline ] && [ -f DeskLine-Companion.exe ] || fail "some files are missing. Unpack the whole download and run install.sh from inside it."

export DEBIAN_FRONTEND=noninteractive
echo "Installing what DeskLine needs (this can take a few minutes)..."
apt-get update -qq
apt-get install -y -qq --no-install-recommends tigervnc-standalone-server openbox fonts-liberation ca-certificates curl >/dev/null

if ! [ -x /usr/bin/google-chrome-stable ]; then
  echo "Installing Google Chrome from Google..."
  deb=$(mktemp --suffix=.deb)
  curl -fsSL -o "$deb" https://dl.google.com/linux/direct/google-chrome-stable_current_amd64.deb || fail "couldn't download Google Chrome."
  chmod 644 "$deb"
  apt-get install -y -qq "$deb" >/dev/null
  rm -f "$deb"
fi

id deskline >/dev/null 2>&1 || useradd --system --home-dir /var/lib/deskline --shell /usr/sbin/nologin deskline
install -d -o deskline -g deskline -m 700 /var/lib/deskline
systemctl stop deskline 2>/dev/null || true
install -d /opt/deskline /etc/opt/chrome/policies/managed
install -m 755 deskline /opt/deskline/deskline
install -m 755 uninstall.sh /opt/deskline/uninstall.sh
install -m 644 DeskLine-Companion.exe /opt/deskline/DeskLine-Companion.exe
install -m 644 LICENSE THIRD_PARTY_NOTICES.md /opt/deskline/
install -m 644 chrome-policy.json /etc/opt/chrome/policies/managed/deskline.json
install -m 644 deskline.service /etc/systemd/system/deskline.service

password=""
if ! grep -q '"webHash": *"[0-9a-f]' /var/lib/deskline/config.json 2>/dev/null; then
  password=$(/opt/deskline/deskline -data /var/lib/deskline -new-password)
  chown -R deskline:deskline /var/lib/deskline
fi

# Open the web page and phone ports to local networks if ufw is in use.
if command -v ufw >/dev/null && ufw status | grep -q "Status: active"; then
  for net in 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16; do
    ufw allow from $net to any port 47616 proto tcp >/dev/null
    ufw allow from $net to any port 5070 proto udp >/dev/null
    ufw allow from $net to any port 40000:41000 proto udp >/dev/null
  done
fi

systemctl daemon-reload
systemctl enable -q deskline
systemctl restart deskline
sleep 3
systemctl is-active -q deskline || fail "DeskLine didn't start. See: journalctl -u deskline"

ip=$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' || true)
[ -n "$ip" ] || ip=$(hostname -I 2>/dev/null | awk '{print $1}' || true)
echo
echo "DeskLine is running. Open this on any computer on your network:"
echo
echo "    https://${ip:-this-server}:47616"
if [ -n "$password" ]; then
  echo "    Password: $password"
  echo
  echo "You can change the password there."
else
  echo "    Your password and settings are unchanged."
fi
echo
echo "The browser will warn about the certificate, because this server made its own."
echo "Choose Advanced, then continue."
