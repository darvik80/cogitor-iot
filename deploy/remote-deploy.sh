#!/usr/bin/env bash
# Remote deploy script — executed on the target VPS via SSH.
# FHS layout, same as the .deb (cogitor-net ADR-0038, Debian Policy §9.1.1):
#   /usr/sbin/cogitor-iot       — daemon binary, root-owned
#   /etc/cogitor-iot            — config.yml written by the wizard, certs, optional .env
#   /var/lib/cogitor-iot        — service state (SQLite database, firmware, avatars)
#   /var/log/cogitor-iot        — file log (cogitor-iot.log)
set -euo pipefail

SERVICE_NAME="__SERVICE_NAME__"
UNIT="/usr/lib/systemd/system/${SERVICE_NAME}.service"
SERVICE_USER="cogitor-iot"

CONFIG_DIR="/etc/cogitor-iot"
STATE_DIR="/var/lib/cogitor-iot"
LOG_DIR="/var/log/cogitor-iot"
LOG_FILE="${LOG_DIR}/cogitor-iot.log"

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
sudo install -d -m 0750 -o "$SERVICE_USER" -g "$SERVICE_USER" "$CONFIG_DIR"
sudo install -d -m 0700 -o "$SERVICE_USER" -g "$SERVICE_USER" "$STATE_DIR"
sudo install -d -m 0750 -o "$SERVICE_USER" -g "$SERVICE_USER" "$LOG_DIR"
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

# --- deploy binary (root-owned, read-only for the service) ---
sudo install -o root -g root -m 0755 /tmp/cogitor-iot.new /usr/sbin/cogitor-iot
rm -f /tmp/cogitor-iot.new

# --- ensure .env exists (create default if missing) ---
# NOTE: JWT_SECRET, ADMIN_* are NOT set here — they are managed by the setup wizard
# which writes /etc/cogitor-iot/config.yml. The .env only provides runtime defaults.
if [ ! -f "$CONFIG_DIR/.env" ]; then
  echo "Creating minimal $CONFIG_DIR/.env (setup wizard will configure the rest)..."
  sudo tee "$CONFIG_DIR/.env" > /dev/null << 'ENVEOF'
# Runtime defaults (setup wizard writes config.yml for persistent settings)
HTTP_ADDR=:8080
MQTT_ADDR=:1883
MQTT_WS_ADDR=:8083
SQLITE_PATH=/var/lib/cogitor-iot/platform.db
LOG_LEVEL=info
ENVEOF
  sudo chown root:"$SERVICE_USER" "$CONFIG_DIR/.env"
  sudo chmod 640 "$CONFIG_DIR/.env"
  echo "Default .env created — run setup wizard to configure admin, JWT, etc."
fi

sudo systemctl restart "$SERVICE_NAME"

sleep 2
systemctl is-active --quiet "$SERVICE_NAME"
curl -fsS --max-time 5 http://127.0.0.1:8080/healthz >/dev/null
echo "deploy ok"
