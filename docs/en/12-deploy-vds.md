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
                                      /var/lib/cogitor-iot/
                                      (or PostgreSQL via DATABASE_DSN)
```

There is one installation layout: the [Debian package](#debian-package) (`make deb`). `deploy/remote-deploy.sh` and the steps below install into the same directories by hand, without dpkg bookkeeping. The layout follows FHS (`cogitor-net` ADR-0038, Debian Policy §9.1.1): the daemon is `/usr/sbin/cogitor-iot`, configuration lives in `/etc/cogitor-iot`, state in `/var/lib/cogitor-iot` and logs in `/var/log/cogitor-iot`. `preinst` refuses hosts that still hold data in older layouts (the pre-2.0 `/opt/cogitor-iot/{lib,etc}` tree or the interim `/var/opt/cogitor-iot` and `/opt/cogitor-iot/var` trees) and prints the migration recipe; [Debian package](#debian-package) lists the paths.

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

The package creates these in `postinst` (a manual setup repeats the same steps). The service user has no home directory. The binary and unit are root-owned; the service owns `/etc/cogitor-iot` (the setup wizard writes `config.yml` and certs there), `/var/lib/cogitor-iot` and `/var/log/cogitor-iot`.

```bash
# On the server
sudo addgroup --system cogitor-iot
sudo adduser --system --ingroup cogitor-iot --home /nonexistent --shell /usr/sbin/nologin --no-create-home cogitor-iot
sudo install -d -m 0750 -o cogitor-iot -g cogitor-iot /etc/cogitor-iot
sudo install -d -m 0700 -o cogitor-iot -g cogitor-iot /var/lib/cogitor-iot
sudo install -d -m 0750 -o cogitor-iot -g cogitor-iot /var/log/cogitor-iot
sudo install -m 0640 -o cogitor-iot -g cogitor-iot /dev/null /var/log/cogitor-iot/cogitor-iot.log
```

### 2. Systemd unit

```ini
# /usr/lib/systemd/system/cogitor-iot.service
[Unit]
Description=Cogitor-IoT
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=cogitor-iot
Group=cogitor-iot
WorkingDirectory=/var/lib/cogitor-iot
EnvironmentFile=-/etc/cogitor-iot/.env
ExecStart=/usr/sbin/cogitor-iot
Restart=on-failure
RestartSec=5
# File log under /var/log/cogitor-iot, rotated via /etc/logrotate.d/cogitor-iot.
StandardOutput=append:/var/log/cogitor-iot/cogitor-iot.log
StandardError=append:/var/log/cogitor-iot/cogitor-iot.log
SyslogIdentifier=cogitor-iot

# State, logs and wizard-written config live in their FHS trees (cogitor-net
# ADR-0038). systemd creates the directories, assigns the service user and makes
# them writable under ProtectSystem=strict, so ReadWritePaths= is not needed.
StateDirectory=cogitor-iot
StateDirectoryMode=0700
LogsDirectory=cogitor-iot
LogsDirectoryMode=0750
ConfigurationDirectory=cogitor-iot
ConfigurationDirectoryMode=0750

# Hardening
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
UMask=0027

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
sudo tee /etc/cogitor-iot/.env << 'EOF'
# --- Required ---
PUBLIC_BASE_URL=https://iot.cogitor.dev
JWT_SECRET=<generate-random-64-chars>
# MQTT TCP/TLS host for devices (behind Cloudflare: a DNS-only name, see "Cloudflare" below)
BROKER_HOST_PUBLIC=iot.cogitor.dev
# MQTT over WebSocket goes through nginx (location /mqtt below)
MQTT_WS_PUBLIC_URL=wss://iot.cogitor.dev/mqtt

# --- Database (SQLite default; or DATABASE_DRIVER=postgres + postgres:// DSN) ---
DATABASE_DRIVER=sqlite
DATABASE_DSN=/var/lib/cogitor-iot/platform.db

# --- Network ---
HTTP_ADDR=:8080
MQTT_ADDR=:1883

# --- Optional ---
TIMEZONE=UTC
TELEMETRY_RETENTION_DAYS=30
LOG_LEVEL=info
EOF

sudo chown root:cogitor-iot /etc/cogitor-iot/.env
sudo chmod 640 /etc/cogitor-iot/.env
```

### 4. First start — setup wizard

There is no admin in env (`ADMIN_*` variables are ignored). On the first start the database is empty, so the platform serves the **setup wizard** on `:8080` (`/setup`, API `/api/v1/setup/*`) instead of the dashboard. It creates the admin user and the default account — see [Operations → setup wizard](11-operations.md#first-start-setup-wizard).

- The setup endpoints are unauthenticated — open the wizard **before** enabling the public nginx site, e.g. via `ssh -L 8080:127.0.0.1:8080 user@HOST` and `http://localhost:8080/setup`.
- In step 1 the DSN default `/var/lib/cogitor-iot/platform.db` is the same path that `DATABASE_DSN` in `.env` points at, and `/var/lib/cogitor-iot` is writable under `ProtectSystem=strict`.
- The wizard persists its result (including the MQTT cert directory) to `/etc/cogitor-iot/config.yml`; `/etc/cogitor-iot` is writable and survives upgrades.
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
# /etc/cogitor-iot/.env
PUBLIC_BASE_URL=https://iot.cogitor.dev
BROKER_HOST_PUBLIC=iot-mqtt.cogitor.dev
MQTT_WS_PUBLIC_URL=wss://iot.cogitor.dev/mqtt
```

In `config.yml` (setup wizard step 7 writes the same): `platform.broker_host_public` and `mqtt.ws_public_url`. Restart the service after a change; device credentials, Settings, MQTT status and the external-plugin endpoint then show the new host. Devices already flashed with the old host need to be re-provisioned.

- The DNS-only name exposes the server IP; that is unavoidable for raw MQTT (Cloudflare Spectrum aside).
- For `mqtts://` the broker certificate must be issued for `iot-mqtt.cogitor.dev` (e.g. `sudo certbot certonly --nginx -d iot-mqtt.cogitor.dev` or a DNS challenge; the cert files under `/etc/cogitor-iot/certs/mqtt/` must be readable by user `cogitor-iot`), not a Cloudflare Origin certificate, which devices do not trust. See [05-mqtt-tls.md](05-mqtt-tls.md).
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
[Manual deploy](#manual-deploy)) installs into the same directories but without
dpkg bookkeeping; pick one per host.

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
scp bin/cogitor-iot darvik@HOST:/tmp/cogitor-iot.new

# On server — install and restart (binary stays root-owned under /usr/sbin)
ssh darvik@HOST '
  sudo install -o root -g root -m 755 /tmp/cogitor-iot.new /usr/sbin/cogitor-iot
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
sudo tail -f /var/log/cogitor-iot/cogitor-iot.log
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

SQLite database and data live in `/var/lib/cogitor-iot/` — not affected during updates. With PostgreSQL the data lives in the database server; back it up with `pg_dump` (see [Operations → Database](11-operations.md#database)).

---

## Debian package

The supported installation: build a `.deb` with `make deb` (runs `deb/build.sh`, needs Linux or WSL with `dpkg-deb`, Node and Go). `ci.yml` builds the same package on every merge request and push, `release.yml` publishes it to the `cogitor-products` registry and attaches it to a Gitea Release on a `v*` tag, and `deploy.yml` installs a published version on the VPS.

```bash
make deb                                   # → dist/cogitor-iot_<version>_amd64.deb (version from version.txt)
sudo apt install ./dist/cogitor-iot_<version>_amd64.deb
```

| Item | Location |
|------|----------|
| Binary | `/usr/sbin/cogitor-iot` (root-owned, not writable by the service) |
| System user / group | `cogitor-iot` (created by `postinst`, home `/nonexistent`, no login shell; removed on `purge`) |
| Config | `/etc/cogitor-iot/config.yml` (written by the setup wizard), certs in `/etc/cogitor-iot/certs/`; shipped example `/etc/cogitor-iot/config.yml.example`, optional operator `/etc/cogitor-iot/.env` |
| Data | `/var/lib/cogitor-iot` (default SQLite file `/var/lib/cogitor-iot/platform.db`, firmware in `/var/lib/cogitor-iot/firmware`) |
| Logs | `/var/log/cogitor-iot/cogitor-iot.log` (rotated by `/etc/logrotate.d/cogitor-iot`) |
| systemd unit | `/usr/lib/systemd/system/cogitor-iot.service` (source: `deb/cogitor-iot.service`) |
| tmpfiles | `/usr/lib/tmpfiles.d/cogitor-iot.conf` (recreates the log directory and file at boot) |

The unit runs as `cogitor-iot` with `WorkingDirectory=/var/lib/cogitor-iot`, optional `EnvironmentFile=/etc/cogitor-iot/.env`, `ProtectSystem=strict` and `UMask=0027`; `StateDirectory=`/`LogsDirectory=`/`ConfigurationDirectory=` create the three directories with their ownership and keep them writable under `ProtectSystem=strict` (so there is no `ReadWritePaths=`). `postinst` creates the identity and directories, enables and (re)starts the service and prints the wizard URL `http://<host>:8080`. The wizard persists its result to `/etc/cogitor-iot/config.yml`; upgrades keep it. `purge` removes the package files, unit, tmpfiles fragment and user, but keeps `/var/lib/cogitor-iot`, `/etc/cogitor-iot` and `/var/log/cogitor-iot` and prints the command to delete them. A host still on an older layout (pre-2.0 `/opt/cogitor-iot/{lib,etc}`, or the interim `/var/opt/cogitor-iot` / `/opt/cogitor-iot/var` trees) is refused by `preinst` with the migration steps. The same setup-wizard security caveats apply — finish it before exposing port 8080.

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
