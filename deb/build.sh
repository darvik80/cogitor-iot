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

# ── Web UI + Linux binary ─────────────────────────────────────────────
# Through the same make targets a developer runs and ci.yml gates on, so the
# ldflags and the frontend pipeline live in exactly one place.
echo "==> Building web UI and Linux binary"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
rm -f bin/cogitor-iot
make build-linux VERSION="$VERSION" COMMIT="$COMMIT"
# A Windows toolchain reached through WSL interop reports success but writes a PE
# (or nothing) — packaging that silently produces an installable but unbootable unit.
[ "$(od -An -tx1 -N4 bin/cogitor-iot 2>/dev/null | tr -d ' ')" = "7f454c46" ] \
    || { echo "ERROR: bin/cogitor-iot is not an ELF binary — build needs a Linux Go toolchain (GOOS=linux honored natively, not go.exe via WSL interop)"; exit 1; }

# ── Prepare staging area ─────────────────────────────────────────────
# FHS layout (cogitor-net ADR-0038, Debian Policy §9.1.1):
#   /usr/sbin/cogitor-iot             — daemon binary (FHS §4.10.1)
#   /etc/cogitor-iot/config.yml.example — package config example (FHS §3.7)
#   /var/lib/cogitor-iot              — service state (FHS §5.8.1)
#   /var/log/cogitor-iot              — file log (FHS §5.10.1)
#   /usr/lib/systemd/system/cogitor-iot.service, /usr/lib/tmpfiles.d/cogitor-iot.conf,
#   /etc/logrotate.d/cogitor-iot
# State, log and config directories are created by postinst and the unit's
# StateDirectory=/LogsDirectory=/ConfigurationDirectory=; only package files
# are shipped in the archive.
STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT

PKG="${STAGE}/cogitor-iot"
mkdir -p "${PKG}/DEBIAN"
mkdir -p "${PKG}/usr/sbin"
mkdir -p "${PKG}/etc/cogitor-iot"
mkdir -p "${PKG}/etc/logrotate.d"
mkdir -p "${PKG}/usr/lib/systemd/system"
mkdir -p "${PKG}/usr/lib/tmpfiles.d"

# Binary
install -m 0755 bin/cogitor-iot "${PKG}/usr/sbin/cogitor-iot"

# Configuration example
install -m 0644 "${PROJECT_ROOT}/config.yml.example" "${PKG}/etc/cogitor-iot/config.yml.example"

# Log rotation
install -m 0644 "${SCRIPT_DIR}/logrotate" "${PKG}/etc/logrotate.d/cogitor-iot"

# Systemd unit (Policy §10.1: /usr/lib/systemd/system, never /lib/systemd/system)
install -m 0644 "${SCRIPT_DIR}/cogitor-iot.service" "${PKG}/usr/lib/systemd/system/cogitor-iot.service"

# tmpfiles fragment (recreates the log file at boot with the service's ownership)
install -m 0644 "${SCRIPT_DIR}/tmpfiles" "${PKG}/usr/lib/tmpfiles.d/cogitor-iot.conf"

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
