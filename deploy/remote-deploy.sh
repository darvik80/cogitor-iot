#!/usr/bin/env bash
# Remote deploy script — executed on the target VPS via SSH.
# Self-contained layout under /opt/cogitor-iot/ with FHS-like subdirs.
set -euo pipefail

SERVICE_NAME="__SERVICE_NAME__"
UNIT="/etc/systemd/system/${SERVICE_NAME}.service"
SERVICE_USER="cogitor-iot"

# Self-contained deployment root
DEPLOY_ROOT="/opt/cogitor-iot"

# --- ensure service user exists ---
if ! id "$SERVICE_USER" >/dev/null 2>&1; then
  sudo useradd -r -s /usr/sbin/nologin -d "$DEPLOY_ROOT" "$SERVICE_USER"
  echo "created user $SERVICE_USER"
fi

# --- ensure directories ---
# /opt/cogitor-iot/{bin,etc,lib} — application (certs under etc/)
# /var/log/cogitor-iot           — logs
sudo mkdir -p "$DEPLOY_ROOT"/{bin,etc/certs,lib}
sudo mkdir -p /var/log/cogitor-iot
sudo chown -R "$SERVICE_USER:$SERVICE_USER" "$DEPLOY_ROOT"
sudo chown -R "$SERVICE_USER:$SERVICE_USER" /var/log/cogitor-iot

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

# --- deploy binary ---
sudo install -o "$SERVICE_USER" -g "$SERVICE_USER" -m 0755 /tmp/cogitor-iot.new "$DEPLOY_ROOT/bin/platform"
rm -f /tmp/cogitor-iot.new

# --- ensure .env exists (create default if missing) ---
# NOTE: JWT_SECRET, ADMIN_* are NOT set here — they are managed by the setup wizard
# which writes them to config.yml. The .env only provides runtime defaults.
if [ ! -f "$DEPLOY_ROOT/etc/.env" ]; then
  echo "Creating minimal $DEPLOY_ROOT/etc/.env (setup wizard will configure the rest)..."
  sudo tee "$DEPLOY_ROOT/etc/.env" > /dev/null << 'ENVEOF'
# Runtime defaults (setup wizard writes config.yml for persistent settings)
HTTP_ADDR=:8080
MQTT_ADDR=:1883
MQTT_WS_ADDR=:8083
SQLITE_PATH=/opt/cogitor-iot/lib/platform.db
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
