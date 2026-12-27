#!/usr/bin/env bash
# Build .deb package for cogitor-iot
# Usage: ./deb/build.sh [version]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
cd "$PROJECT_ROOT"

# ── Version ──────────────────────────────────────────────────────────
if [ -n "${1:-}" ]; then
    VERSION="$1"
elif [ -f "$PROJECT_ROOT/version.txt" ]; then
    VERSION="$(tr -d '[:space:]' < "$PROJECT_ROOT/version.txt")"
else
    VERSION="0.0.0-$(date +%Y%m%d)"
fi
echo "==> Building cogitor-iot_${VERSION}_amd64.deb"

# ── Build web UI ─────────────────────────────────────────────────────
echo "==> Building web UI"
cd web && npm ci && npm run build
cd "$PROJECT_ROOT"

# ── Build Linux binary ───────────────────────────────────────────────
echo "==> Building Linux binary"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
rm -f bin/platform
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w -X main.Version=${VERSION} -X main.Commit=${COMMIT}" -o bin/platform ./cmd/cogitor-iot
# A Windows toolchain reached through WSL interop reports success but writes a PE
# (or nothing) — packaging that silently produces an installable but unbootable unit.
[ "$(od -An -tx1 -N4 bin/platform 2>/dev/null | tr -d ' ')" = "7f454c46" ] \
    || { echo "ERROR: bin/platform is not an ELF binary — build needs a Linux Go toolchain (GOOS=linux honored natively, not go.exe via WSL interop)"; exit 1; }

# ── Prepare staging area ─────────────────────────────────────────────
# Layout:
#   /opt/cogitor-iot/{bin,etc,lib} — application (certs go under etc/)
#   /var/log/cogitor-iot           — logs
#   /etc/logrotate.d/cogitor-iot   — log rotation
STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT

PKG="${STAGE}/cogitor-iot"
mkdir -p "${PKG}/DEBIAN"
mkdir -p "${PKG}/opt/cogitor-iot/bin"
mkdir -p "${PKG}/opt/cogitor-iot/etc/certs"
mkdir -p "${PKG}/opt/cogitor-iot/lib"
mkdir -p "${PKG}/var/log/cogitor-iot"
mkdir -p "${PKG}/etc/logrotate.d"
mkdir -p "${PKG}/lib/systemd/system"

# Binary
install -m 0755 bin/platform "${PKG}/opt/cogitor-iot/bin/platform"

# NOTE: config.yml is NOT shipped — postinst creates a placeholder only on
#       fresh install.  On upgrade the existing file is preserved by dpkg.

# Log rotation
install -m 0644 "${SCRIPT_DIR}/logrotate" "${PKG}/etc/logrotate.d/cogitor-iot"

# Systemd unit
install -m 0644 "${SCRIPT_DIR}/cogitor-iot.service" "${PKG}/lib/systemd/system/cogitor-iot.service"

# Directory ownership
chmod 0755 "${PKG}/opt/cogitor-iot"
chmod 0755 "${PKG}/opt/cogitor-iot/etc"
chmod 0755 "${PKG}/opt/cogitor-iot/etc/certs"
chmod 0755 "${PKG}/opt/cogitor-iot/lib"
chmod 0755 "${PKG}/var/log/cogitor-iot"

# ── DEBIAN control files ─────────────────────────────────────────────
sed "s/^Version:.*/Version: ${VERSION}/" "${SCRIPT_DIR}/DEBIAN/control" \
    > "${PKG}/DEBIAN/control"

for f in preinst postinst prerm postrm; do
    install -m 0755 "${SCRIPT_DIR}/DEBIAN/${f}" "${PKG}/DEBIAN/${f}"
done

# ── Build .deb ───────────────────────────────────────────────────────
mkdir -p dist
echo "==> Running dpkg-deb"
dpkg-deb --build --root-owner-group "${PKG}" "dist/cogitor-iot_${VERSION}_amd64.deb"

echo ""
echo "==> Package ready: dist/cogitor-iot_${VERSION}_amd64.deb"
ls -lh "dist/cogitor-iot_${VERSION}_amd64.deb"
echo ""
echo "Install with:"
echo "  sudo dpkg -i dist/cogitor-iot_${VERSION}_amd64.deb"
echo "  sudo apt-get install -f   # fix dependencies if needed"
