#!/usr/bin/env bash
# Install r6route-server as a systemd service. Run from the extracted release
# directory as root:  sudo ./install.sh
set -euo pipefail
BIN=$(ls r6route-server* 2>/dev/null | grep -v '\.tar\.gz$' | head -1)
[ -n "$BIN" ] || { echo "r6route-server binary not found in $(pwd)"; exit 1; }
install -m 0755 "$BIN" /usr/local/bin/r6route-server
id r6route >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin r6route
mkdir -p /etc/r6route
if [ ! -f /etc/r6route/server.env ]; then
  KEY=$(/usr/local/bin/r6route-server keygen)
  sed "s/^R6ROUTE_KEY=.*/R6ROUTE_KEY=$KEY/" server.env.example > /etc/r6route/server.env
  # busy polling only makes sense with a spare core
  if [ "$(nproc)" -lt 2 ]; then sed -i 's/ --busy-poll --cpu 1//' /etc/r6route/server.env; fi
  chmod 600 /etc/r6route/server.env
  chown r6route /etc/r6route/server.env
fi
install -m 0644 99-r6route.conf /etc/sysctl.d/99-r6route.conf
sysctl --system >/dev/null || true
install -m 0644 r6route-server.service /etc/systemd/system/r6route-server.service
systemctl daemon-reload
systemctl enable --now r6route-server
# open the firewall if ufw is in use
if command -v ufw >/dev/null && ufw status | grep -q active; then ufw allow 7000:7003/udp; fi
echo
echo "r6route-server is running. Client key:"
grep '^R6ROUTE_KEY=' /etc/r6route/server.env | cut -d= -f2
echo "Relay address: $(curl -fsS4 https://api.ipify.org 2>/dev/null || hostname -I | awk '{print $1}'):7000"
