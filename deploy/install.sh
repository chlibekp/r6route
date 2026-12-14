#!/usr/bin/env bash
# Install r6route-server as a systemd service. Run as root from the extracted
# release directory (or from deploy/ in a repo checkout after `cargo build --release`):
#   sudo ./install.sh
set -euo pipefail
cd "$(dirname "$(readlink -f "$0")")"

die() { echo "error: $*" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || die "run as root (sudo ./install.sh)"

# binary: release tarball layout, repo checkout, or already installed
BIN=""
for c in r6route-server-linux-* r6route-server ../server/target/release/r6route-server \
         ../server/target/*/release/r6route-server /usr/local/bin/r6route-server; do
  if [ -f "$c" ] && [ -x "$c" ] && [[ "$c" != *.tar.gz ]]; then BIN=$c; break; fi
done
[ -n "$BIN" ] || die "r6route-server binary not found (looked next to install.sh and in ../server/target)"
for f in r6route-server.service 99-r6route.conf; do
  [ -f "$f" ] || die "$f missing next to install.sh"
done

[ "$(readlink -f "$BIN")" = /usr/local/bin/r6route-server ] || install -m 0755 "$BIN" /usr/local/bin/r6route-server
id r6route >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin r6route
mkdir -p /etc/r6route

ENV=/etc/r6route/server.env
# (re)create the config if it is missing or has no key (e.g. a broken earlier run)
if ! grep -qE '^R6ROUTE_KEY=.+' "$ENV" 2>/dev/null; then
  KEY=$(/usr/local/bin/r6route-server keygen)
  ARGS="--realtime --busy-poll --cpu 1"
  # busy polling only makes sense with a spare core
  [ "$(nproc)" -ge 2 ] || ARGS="--realtime"
  tmp=$(mktemp)
  cat > "$tmp" <<EOF
# r6route relay config. Restart after editing: systemctl restart r6route-server
R6ROUTE_KEY=$KEY
R6ROUTE_PORTS=7000,7001,7002,7003
# --busy-poll burns one core for the lowest latency; remove it on tiny VPSes.
R6ROUTE_ARGS=$ARGS
EOF
  install -m 0600 -o r6route "$tmp" "$ENV"
  rm -f "$tmp"
  echo "wrote $ENV"
fi

install -m 0644 99-r6route.conf /etc/sysctl.d/99-r6route.conf
sysctl --system >/dev/null || true
install -m 0644 r6route-server.service /etc/systemd/system/r6route-server.service
systemctl daemon-reload
systemctl reset-failed r6route-server >/dev/null 2>&1 || true
systemctl enable r6route-server >/dev/null
systemctl restart r6route-server

# open the firewall if ufw is in use
if command -v ufw >/dev/null && ufw status | grep -q active; then ufw allow 7000:7003/udp; fi

sleep 1
if systemctl is-active --quiet r6route-server; then
  echo
  echo "r6route-server is running."
  echo "  key:    $(grep '^R6ROUTE_KEY=' "$ENV" | cut -d= -f2-)"
  echo "  relay:  $(curl -fsS4 --max-time 3 https://api.ipify.org 2>/dev/null || hostname -I | awk '{print $1}'):7000"
  echo "  logs:   journalctl -u r6route-server -f"
  echo "Remember to allow UDP 7000-7003 in your provider's firewall / security group."
else
  echo
  echo "r6route-server failed to start. Last log lines:"
  journalctl -u r6route-server -n 20 --no-pager
  exit 1
fi
