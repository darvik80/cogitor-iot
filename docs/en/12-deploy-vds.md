# Deploy to VDS (systemd, no Docker)

Production deployment on a virtual server. The platform is a **single Go binary** managed by systemd. No Docker, no extra processes.

**Result:** `iot.cogitor.dev` — dashboard over HTTPS, MQTT over TCP and WebSocket.

---

## Architecture

```
Internet
  │
  ├── https://iot.cogitor.dev        → nginx → localhost:8080 (HTTP)
  ├── wss://iot.cogitor.dev/mqtt     → nginx → localhost:8083 (WS)
  └── iot.cogitor.dev:1883           → MQTT TCP (direct)
                                            │
                                      ┌──────┴──────┐
                                      │   systemd   │
                                      │ cogitor-iot │
                                      │ (Go binary) │
                                      └──────┬──────┘
                                            │
                                      SQLite WAL
                                      /opt/cogitor-iot/data/
                                      (or PostgreSQL via DATABASE_DSN)
```

Two installation options are described below: a manual layout under `/opt/cogitor-iot` (installed by `deploy/remote-deploy.sh`) and the [Debian package](#debian-package) (`make deb`) with its own layout.

---

## CI/CD pipeline

```mermaid
graph TB
    DEV["Merge request<br/>(development branch)"] --> CI["ci.yml<br/>(vet, go test, dashboard lint + tests + build, .deb build)"]
    CI -->|"green"| MR["merge into master<br/>(builds, deploys nothing)"]
    MR --> TAG["tag vX.Y.Z<br/>(version.txt = tag)"]

    %% tag → artifacts
    TAG --> REL["release.yml<br/>(one build per release)"]
    REL -->|"generic package"| PKG["cogitor-products<br/>(latest and X.Y.Z slots)"]
    REL -->|"buildx + push"| HUB["Docker Hub<br/>(X.Y.Z, latest)"]
    REL --> GREL["Gitea Release<br/>(.deb as asset)"]

    %% artifacts → hosts (manual only)
    PKG --> DEP["deploy.yml<br/>(workflow_dispatch only + confirm)"]
    DEP -->|"target=vds"| VPS["VPS<br/>(dpkg -i → systemctl → /healthz)"]
    DEP -->|"target=docker"| NAS["Synology<br/>(docker build → recreate → health)"]

    style DEV fill:#16213e,stroke:#1a1a2e,color:#eee
    style CI fill:#0f3460,stroke:#16213e,color:#eee
    style MR fill:#16213e,stroke:#1a1a2e,color:#eee
    style TAG fill:#16213e,stroke:#1a1a2e,color:#eee
    style REL fill:#1a1a2e,stroke:#0f3460,color:#eee
    style PKG fill:#0f3460,stroke:#16213e,color:#eee
    style HUB fill:#0f3460,stroke:#16213e,color:#eee
    style GREL fill:#0f3460,stroke:#16213e,color:#eee
    style DEP fill:#1a1a2e,stroke:#0f3460,color:#eee
    style VPS fill:#16213e,stroke:#1a1a2e,color:#eee
    style NAS fill:#16213e,stroke:#1a1a2e,color:#eee
```

---

## Prerequisites

| Component | Requirement |
|-----------|------------|
| VPS | Linux (Ubuntu 22+, Debian 12+), 512 MB RAM, 1 vCPU |
| DNS | `iot.cogitor.dev` → server IP |
| SSH | User with `sudo NOPASSWD` |
| nginx | For HTTPS and WSS TLS termination |
| Domain | For Let's Encrypt (or self-signed for internal use) |

---

## Server setup

### 1. User and directories

```bash
# On the server
sudo useradd -r -m -d /opt/cogitor-iot -s /usr/sbin/nologin cogitor-iot
sudo mkdir -p /opt/cogitor-iot/{bin,data,etc}
sudo chown -R cogitor-iot:cogitor-iot /opt/cogitor-iot
```

### 2. Systemd unit

```ini
# /etc/systemd/system/cogitor-iot.service
[Unit]
Description=Cogitor-IoT
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=cogitor-iot
Group=cogitor-iot
WorkingDirectory=/opt/cogitor-iot
EnvironmentFile=/opt/cogitor-iot/etc/.env
ExecStart=/opt/cogitor-iot/bin/platform
Restart=on-failure
RestartSec=5
StandardOutput=journal
StandardError=journal
SyslogIdentifier=cogitor-iot

# Hardening
NoNewPrivileges=true
ProtectSystem=strict
ReadWritePaths=/opt/cogitor-iot/data
ProtectHome=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable cogitor-iot
```

### 3. Environment variables

The binary itself does not read `.env`; here the file is loaded by systemd via `EnvironmentFile=` in the unit above. Values set here are OS env and therefore override any `config.yml`.

```bash
sudo tee /opt/cogitor-iot/etc/.env << 'EOF'
# --- Required ---
PUBLIC_BASE_URL=https://iot.cogitor.dev
JWT_SECRET=<generate-random-64-chars>
# MQTT TCP/TLS host for devices (behind Cloudflare: a DNS-only name, see "Cloudflare" below)
BROKER_HOST_PUBLIC=iot.cogitor.dev
# MQTT over WebSocket goes through nginx (location /mqtt below)
MQTT_WS_PUBLIC_URL=wss://iot.cogitor.dev/mqtt

# --- Database (SQLite default; or DATABASE_DRIVER=postgres + postgres:// DSN) ---
DATABASE_DRIVER=sqlite
DATABASE_DSN=/opt/cogitor-iot/data/platform.db

# --- Network ---
HTTP_ADDR=:8080
MQTT_ADDR=:1883

# --- Optional ---
TIMEZONE=UTC
TELEMETRY_RETENTION_DAYS=30
LOG_LEVEL=info
EOF

sudo chown cogitor-iot:cogitor-iot /opt/cogitor-iot/etc/.env
sudo chmod 600 /opt/cogitor-iot/etc/.env
```

### 4. First start — setup wizard

There is no admin in env (`ADMIN_*` variables are ignored). On the first start the database is empty, so the platform serves the **setup wizard** on `:8080` (`/setup`, API `/api/v1/setup/*`) instead of the dashboard. It creates the admin user and the default account — see [Operations → setup wizard](11-operations.md#first-start-setup-wizard).

- The setup endpoints are unauthenticated — open the wizard **before** enabling the public nginx site, e.g. via `ssh -L 8080:127.0.0.1:8080 user@HOST` and `http://localhost:8080/setup`.
- In step 1 set the DSN to the same value as `DATABASE_DSN` in `.env` (`/opt/cogitor-iot/data/platform.db`); the wizard's default `/opt/cogitor-iot/lib/platform.db` is not writable under this unit's `ProtectSystem=strict`.
- With this unit only `/opt/cogitor-iot/data` is writable, so the wizard cannot persist `config.yml` (a `failed to write config.yml` warning is expected); the values in `.env` remain the source of truth.
- Restart the service after the wizard completes so the setup routes are unmounted.

---

## nginx (TLS termination)

```nginx
# /etc/nginx/sites-available/cogitor-iot
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 443 ssl http2;
    server_name iot.cogitor.dev;

    ssl_certificate     /etc/letsencrypt/live/iot.cogitor.dev/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/iot.cogitor.dev/privkey.pem;

    # Dashboard + API (WebSocket upgrades for /api/v1/ws)
    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_read_timeout 86400;
    }

    # MQTT over WebSocket
    location /mqtt {
        proxy_pass http://127.0.0.1:8083;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_set_header Host $host;
        proxy_read_timeout 86400;
    }
}

server {
    listen 80;
    server_name iot.cogitor.dev;
    return 301 https://$host$request_uri;
}
```

```bash
sudo ln -s /etc/nginx/sites-available/cogitor-iot /etc/nginx/sites-enabled/
sudo certbot --nginx -d iot.cogitor.dev
sudo nginx -t && sudo systemctl reload nginx
```

**Firewall ports:**

| Port | Protocol | Purpose |
|------|----------|---------|
| 80 | TCP | HTTP → redirect to HTTPS |
| 443 | TCP | HTTPS (dashboard + API + WSS) |
| 1883 | TCP | MQTT TCP (for devices) |
| 8883 | TCP | MQTT over TLS (only if `MQTT_TLS_CERT` / `MQTT_TLS_KEY` are configured) |

---

## Cloudflare

Cloudflare's proxy (orange cloud) passes only HTTP(S) and WebSocket on standard ports. HTTPS, the dashboard WebSocket and MQTT over WebSocket (`wss://…/mqtt` via nginx) work through it; MQTT over TCP (1883) and TLS (8883) do not. Publish MQTT under a separate **DNS-only** (grey cloud) name that points to the server IP:

| DNS record | Proxy | Used for |
|---|---|---|
| `iot.cogitor.dev` → server IP | proxied | dashboard, API, `wss://iot.cogitor.dev/mqtt` |
| `iot-mqtt.cogitor.dev` → server IP | DNS only | `mqtt://iot-mqtt.cogitor.dev:1883`, `mqtts://iot-mqtt.cogitor.dev:8883` |

```bash
# /opt/cogitor-iot/etc/.env
PUBLIC_BASE_URL=https://iot.cogitor.dev
BROKER_HOST_PUBLIC=iot-mqtt.cogitor.dev
MQTT_WS_PUBLIC_URL=wss://iot.cogitor.dev/mqtt
```

In `config.yml` (setup wizard step 7 writes the same): `platform.broker_host_public` and `mqtt.ws_public_url`. Restart the service after a change; device credentials, Settings, MQTT status and the external-plugin endpoint then show the new host. Devices already flashed with the old host need to be re-provisioned.

- The DNS-only name exposes the server IP; that is unavoidable for raw MQTT (Cloudflare Spectrum aside).
- For `mqtts://` the broker certificate must be issued for `iot-mqtt.cogitor.dev` (e.g. `sudo certbot certonly --nginx -d iot-mqtt.cogitor.dev` or a DNS challenge; the `iot` user must be able to read the key), not a Cloudflare Origin certificate, which devices do not trust. See [05-mqtt-tls.md](05-mqtt-tls.md).
- Under SSL mode **Full (strict)** nginx still needs a valid certificate for `iot.cogitor.dev` (Let's Encrypt or a Cloudflare Origin certificate).

---

## Deploying the binary

### From CI (manual run)

Nothing installs on this host by itself: `.gitea/workflows/deploy.yml` runs only
when started by hand, with `target=vds` and a `confirm` input that has to repeat
the deploy host. It does not build — it downloads the `.deb` that
`release.yml` published for that version and installs it:

1. Resolve `cogitor-iot_<version>_amd64.deb` from the `cogitor-products` registry slot
2. Read the package fields (`dpkg-deb -f` — Package, Version, Architecture) before touching the host
3. `scp` to the server, `sudo dpkg -i`, `apt-get install -f`
4. Wait until `systemctl is-active cogitor-iot` and `http://127.0.0.1:8080/healthz` both pass

The binary path (`make build-linux` + `deploy/remote-deploy.sh`, described under
[Manual deploy](#manual-deploy)) installs under the same `/opt/cogitor-iot`
layout but without dpkg bookkeeping; pick one per host.

**Gitea secrets:**

| Secret | Value |
|--------|-------|
| `COGITOR_DEPLOY_HOST` | The SSH host the `.deb` is installed on — also the string `confirm` must repeat. With a CDN in front of the dashboard this is the origin name, not the proxied one: `iot.cogitor.dev` answers at Cloudflare, which has no SSH |
| `COGITOR_DEPLOY_USER` | SSH user with sudo NOPASSWD |
| `COGITOR_DEPLOY_SSH_KEY` | ed25519 private key (pubkey in `authorized_keys`) |
| `DEB_GITEA_TOKEN` | Reads the package from the `cogitor-products` registry |

### Manual deploy

```bash
# Locally — build and upload
make build-linux
scp bin/platform darvik@HOST:/tmp/cogitor-iot.new

# On server — install and restart
ssh darvik@HOST '
  sudo install -o cogitor-iot -g cogitor-iot -m 755 /tmp/cogitor-iot.new /opt/cogitor-iot/bin/platform
  sudo systemctl restart cogitor-iot
  sleep 2
  systemctl is-active --quiet cogitor-iot && echo "OK" || echo "FAILED"
'
```

---

## Verification

```bash
# Service status
sudo systemctl status cogitor-iot

# Logs
sudo journalctl -u cogitor-iot -f

# Health endpoints
curl -fsS https://iot.cogitor.dev/healthz   # liveness
curl -fsS https://iot.cogitor.dev/readyz    # readiness (MQTT + DB)

# MQTT — subscribe with device credentials to the device's own downlink topics
# (wildcard '#' is rejected by the broker ACL)
mosquitto_sub -h iot.cogitor.dev -u 'product.device' -P '<token>' -v -t 'v1/me/r/req'
# publish a test telemetry message
mosquitto_pub -h iot.cogitor.dev -u 'product.device' -P '<token>' -t 'v1/t' -m '{"temp":21.5}'
```

---

## Updating the platform

A release tag (`vX.Y.Z`) builds and publishes the `.deb`; the host is updated only when
`.gitea/workflows/deploy.yml` is run by hand with `target=vds` and that version:
1. Downloads the published `.deb`
2. Installs it with `dpkg -i` (service restart ~2 seconds downtime)
3. Verifies the unit is active and answering `/healthz`

SQLite database and data in `/opt/cogitor-iot/data/` — not affected during updates. With PostgreSQL the data lives in the database server; back it up with `pg_dump` (see [Operations → Database](11-operations.md#database)).

---

## Debian package

Alternative to the manual layout above: build a `.deb` with `make deb` (runs `deb/build.sh`, needs Linux or WSL with `dpkg-deb`, Node and Go). `ci.yml` builds the same package on every merge request and push, `release.yml` publishes it to the `cogitor-products` registry and attaches it to a Gitea Release on a `v*` tag, and `deploy.yml` installs a published version on the VPS.

```bash
make deb                                   # → dist/cogitor-iot_<version>_amd64.deb (version from version.txt)
sudo dpkg -i dist/cogitor-iot_<version>_amd64.deb
```

| Item | Location |
|------|----------|
| Binary | `/opt/cogitor-iot/bin/platform` |
| System user / group | `cogitor-iot` (created by `preinst`, home `/opt/cogitor-iot`, no login shell) |
| Config | `/opt/cogitor-iot/etc/config.yml` (placeholder on fresh install; written by the setup wizard), optional `/opt/cogitor-iot/etc/.env`, certs in `/opt/cogitor-iot/etc/certs/` |
| Data | `/opt/cogitor-iot/lib` (default SQLite file `/opt/cogitor-iot/lib/platform.db`, firmware in `lib/firmware`) |
| Logs | `/var/log/cogitor-iot/platform.log` (rotated by `/etc/logrotate.d/cogitor-iot`) |
| systemd unit | `/lib/systemd/system/cogitor-iot.service` (source: `deb/cogitor-iot.service`) |

The platform unit runs as `cogitor-iot` with `WorkingDirectory=/opt/cogitor-iot`, optional `EnvironmentFile=/opt/cogitor-iot/etc/.env` and `ProtectSystem=strict` with `ReadWritePaths=/opt/cogitor-iot/etc /opt/cogitor-iot/lib /var/log/cogitor-iot`. `postinst` enables and (re)starts the service and prints the wizard URL `http://<host>:8080`. Because `/opt/cogitor-iot/etc` is writable, the wizard persists its result to `/opt/cogitor-iot/etc/config.yml`; upgrades keep that file. The same setup-wizard security caveats apply — finish it before exposing port 8080.

---

## Endpoints summary

| Service | URL |
|---------|-----|
| Dashboard / API | `https://iot.cogitor.dev` |
| WebSocket | `wss://iot.cogitor.dev/api/v1/ws` |
| MQTT TCP | `iot.cogitor.dev:1883` |
| MQTT TLS (optional) | `mqtts://iot.cogitor.dev:8883` |
| MQTT WebSocket | `wss://iot.cogitor.dev/mqtt` |
| Healthcheck | `https://iot.cogitor.dev/healthz` |

Docker / Synology: [13-deploy-docker.md](13-deploy-docker.md).
