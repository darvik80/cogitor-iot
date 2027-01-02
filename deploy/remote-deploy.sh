#!/usr/bin/env bash
# Remote deploy script — executed on the target VPS via SSH.
# Layout matches the .deb and the common service rule
# (cogitor-net docs/playbooks/service-account.md):
#   /opt/cogitor-iot/{bin,etc}       — root-owned, immutable
#   /var/opt/cogitor-iot/{lib,etc}   — service state and wizard config/certs
#   /var/opt/cogitor-iot/log         — file log
set -euo pipefail

SERVICE_NAME="__SERVICE_NAME__"
UNIT="/etc/systemd/system/${SERVICE_NAME}.service"
SERVICE_USER="cogitor-iot"

DEPLOY_ROOT="/opt/cogitor-iot"
STATE_ROOT="/var/opt/cogitor-iot"
LOG_FILE="${STATE_ROOT}/log/cogitor-iot.log"

# --- ensure service user/group exist ---
if ! getent group "$SERVICE_USER" >/dev/null 2>&1; then
  sudo addgroup --system "$SERVICE_USER"
fi
if ! getent passwd "$SERVICE_USER" >/dev/null 2>&1; then
  sudo adduser --system --ingroup "$SERVICE_USER" --home /nonexistent \
    --shell /usr/sbin/nologin --no-create-home "$SERVICE_USER"
  echo "created user $SERVICE_USER"
fi

# --- ensure directories ---
sudo install -d -m 0755 -o root -g root "$DEPLOY_ROOT" "$DEPLOY_ROOT/bin" "$STATE_ROOT"
sudo install -d -m 0750 -o root -g "$SERVICE_USER" "$DEPLOY_ROOT/etc"
sudo install -d -m 0700 -o "$SERVICE_USER" -g "$SERVICE_USER" "$STATE_ROOT/lib" "$STATE_ROOT/etc"
sudo install -d -m 2750 -o root -g "$SERVICE_USER" "$STATE_ROOT/log"
if [ ! -e "$LOG_FILE" ]; then
  sudo install -m 0640 -o "$SERVICE_USER" -g "$SERVICE_USER" /dev/null "$LOG_FILE"
fi

# --- install systemd unit (idempotent) ---
if [ ! -f "$UNIT" ] || ! cmp -s /tmp/cogitor-iot.service "$UNIT"; then
  sudo install -m 0644 /tmp/cogitor-iot.service "$UNIT"
  sudo systemctl daemon-reload
  sudo systemctl enable "$SERVICE_NAME"
  echo "service file installed & enabled"
else
  echo "service file unchanged"
fi
rm -f /tmp/cogitor-iot.service

# --- deploy binary (root-owned; the service never writes under /opt) ---
sudo install -o root -g root -m 0755 /tmp/cogitor-iot.new "$DEPLOY_ROOT/bin/cogitor-iot"
rm -f /tmp/cogitor-iot.new

# --- ensure .env exists (create default if missing) ---
# NOTE: JWT_SECRET, ADMIN_* are NOT set here — they are managed by the setup wizard
# which writes /var/opt/cogitor-iot/etc/config.yml. The .env only provides runtime defaults.
if [ ! -f "$DEPLOY_ROOT/etc/.env" ]; then
  echo "Creating minimal $DEPLOY_ROOT/etc/.env (setup wizard will configure the rest)..."
  sudo tee "$DEPLOY_ROOT/etc/.env" > /dev/null << 'ENVEOF'
# Runtime defaults (setup wizard writes config.yml for persistent settings)
HTTP_ADDR=:8080
MQTT_ADDR=:1883
MQTT_WS_ADDR=:8083
SQLITE_PATH=/var/opt/cogitor-iot/lib/platform.db
LOG_LEVEL=info
ENVEOF
  sudo chown root:"$SERVICE_USER" "$DEPLOY_ROOT/etc/.env"
  sudo chmod 640 "$DEPLOY_ROOT/etc/.env"
  echo "Default .env created — run setup wizard to configure admin, JWT, etc."
fi

sudo systemctl restart "$SERVICE_NAME"

sleep 2
systemctl is-active --quiet "$SERVICE_NAME"
curl -fsS --max-time 5 http://127.0.0.1:8080/healthz >/dev/null
echo "deploy ok"
