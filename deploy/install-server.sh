#!/usr/bin/env bash
# TechRx RMM server installer for Ubuntu/Debian (x86_64 or ARM64).
#
# From a release (nothing else needed):
#   curl -fsSL https://raw.githubusercontent.com/dnasty0525/techrx-rmm/main/deploy/install-server.sh | sudo bash -s rmm.example.com
# From a checkout after `make release`: sudo ./deploy/install-server.sh rmm.example.com
#
# Re-running it upgrades the binaries and keeps your data.
# Pin a version with RMM_VERSION=v1.0.0.
set -euo pipefail
DOMAIN=${1:?usage: install-server.sh <domain, e.g. rmm.example.com>}
REPO=dnasty0525/techrx-rmm
VERSION=${RMM_VERSION:-latest}
[ "$(id -u)" = 0 ] || { echo "run as root (sudo)"; exit 1; }

case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "unsupported CPU $(uname -m)"; exit 1 ;;
esac

apt-get update -qq && apt-get install -y -qq curl ca-certificates >/dev/null
id rmm &>/dev/null || useradd --system --home /opt/rmm --shell /usr/sbin/nologin rmm
mkdir -p /opt/rmm/data /opt/rmm/dist

if [ -x dist/rmm-server-linux-$ARCH ] && [ -f dist/rmm-agent-windows-amd64.exe ]; then
  echo "Using local build in ./dist"
  install -m 755 dist/rmm-server-linux-$ARCH /opt/rmm/rmm-server
  cp dist/rmm-agent-* /opt/rmm/dist/
else
  if [ "$VERSION" = latest ]; then BASE="https://github.com/$REPO/releases/latest/download"
  else BASE="https://github.com/$REPO/releases/download/$VERSION"; fi
  echo "Downloading $VERSION release from github.com/$REPO"
  TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
  FILES="rmm-server-linux-$ARCH rmm-agent-windows-amd64.exe rmm-agent-windows-arm64.exe rmm-agent-linux-amd64 rmm-agent-linux-arm64 rmm-agent-linux-arm rmm-agent-darwin-amd64 rmm-agent-darwin-arm64"
  curl -fsSL "$BASE/SHA256SUMS" -o "$TMP/SHA256SUMS"
  for f in $FILES; do curl -fsSL "$BASE/$f" -o "$TMP/$f"; done
  (cd "$TMP" && grep -E " ($(echo $FILES | tr ' ' '|'))$" SHA256SUMS | sha256sum -c --quiet) || { echo "checksum mismatch, aborting"; exit 1; }
  install -m 755 "$TMP/rmm-server-linux-$ARCH" /opt/rmm/rmm-server
  cp "$TMP"/rmm-agent-* /opt/rmm/dist/
fi
chown -R rmm:rmm /opt/rmm && chmod 700 /opt/rmm/data

cat > /etc/systemd/system/rmm-server.service <<UNIT
[Unit]
Description=TechRx RMM server
After=network-online.target
Wants=network-online.target

[Service]
User=rmm
Group=rmm
WorkingDirectory=/opt/rmm
ExecStart=/opt/rmm/rmm-server -listen 127.0.0.1:8443 -data /opt/rmm/data -agents /opt/rmm/dist
Restart=always
RestartSec=5
NoNewPrivileges=true
ProtectSystem=strict
ReadWritePaths=/opt/rmm/data
ProtectHome=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable rmm-server >/dev/null
systemctl restart rmm-server

if ! command -v caddy >/dev/null; then
  apt-get install -y -qq debian-keyring debian-archive-keyring apt-transport-https gnupg >/dev/null
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor --yes -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' > /etc/apt/sources.list.d/caddy-stable.list
  apt-get update -qq && apt-get install -y -qq caddy >/dev/null
fi
cat > /etc/caddy/Caddyfile <<CADDY
$DOMAIN {
	encode gzip
	reverse_proxy 127.0.0.1:8443
}
CADDY
systemctl reload caddy || systemctl restart caddy

# open the host firewall if one is active (cloud firewalls/security lists are separate)
if command -v ufw >/dev/null && ufw status | grep -q "Status: active"; then ufw allow 80,443/tcp >/dev/null; fi
# Oracle Cloud Ubuntu images ship an iptables REJECT rule that ufw doesn't manage.
# The ACCEPT must sit *above* the first REJECT in INPUT to have any effect.
REJECT_LINE=$(iptables -L INPUT --line-numbers -n 2>/dev/null | awk '$2=="REJECT"{print $1; exit}')
if [ -n "$REJECT_LINE" ]; then
  iptables -D INPUT -p tcp -m multiport --dports 80,443 -j ACCEPT 2>/dev/null || true   # drop a misplaced copy
  REJECT_LINE=$(iptables -L INPUT --line-numbers -n | awk '$2=="REJECT"{print $1; exit}')
  iptables -I INPUT "$REJECT_LINE" -p tcp -m multiport --dports 80,443 -j ACCEPT
  command -v netfilter-persistent >/dev/null && netfilter-persistent save >/dev/null
fi

echo
echo "TechRx RMM is running."
echo "  1. Make sure DNS for $DOMAIN points at this server and ports 80/443 are open in your cloud firewall"
echo "     (Oracle: VCN > Subnet > Security List > Ingress rule, Destination Port 80,443; also check any Network Security Group)."
echo "  2. Open https://$DOMAIN and create the admin account."
echo "  3. Set Settings > General > Public URL to https://$DOMAIN"
echo "Logs: journalctl -u rmm-server -f   |   Data: /opt/rmm/data (back this up)"
