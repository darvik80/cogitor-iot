# Deploy Docker (Synology / compose)

Containerized platform deployment — convenient for NAS (Synology, QNAP) or any Docker host. Multi-stage build: Node.js → Go → Alpine (final image ~30 MB).

Ways to run the same image:

- **Docker Hub** — prebuilt multi-arch image `darvik80/cogitor-iot`, no repository or build tools needed on the host (see [From Docker Hub](#from-docker-hub));
- **Docker Compose** — root `docker-compose.yml` (service `platform`, optional `nodered`), ports and host folders in `.env`;
- **`docker run`** — any host, local build;
- **Gitea CI** — `.gitea/workflows/deploy.yml` with `target=docker` rebuilds the image and recreates the container on the Synology runner; it starts only by hand, with a confirmation.

Production on VPS uses systemd instead — see [12-deploy-vds.md](12-deploy-vds.md).

---

## Image layout

```
docker build -t localhost/cogitor-iot:latest .
         │
         ├── node:26-bookworm     → npm ci && npm run build  (React SPA)
         ├── golang:1.27-bookworm → go build                 (Go binary + embedded SPA)
         └── alpine:3.24          → /opt/cogitor-iot/bin/cogitor-iot
                                    │
                              ┌─────┴──────┐
                              │  Container │   user "platform" (uid 1000)
                              │  :8080 HTTP│   via docker-entrypoint.sh (su-exec)
                              │  :1883 MQTT│
                              │  :8083 WS  │
                              │  :8883 TLS │
                              └─────┬──────┘
                                    │
                 <host dir>/
                 ├── data/ → /var/opt/cogitor-iot/lib   SQLite platform.db + firmware/
                 └── etc/  → /var/opt/cogitor-iot/etc   config.yml (setup wizard) + certs/
```

Image facts (`Dockerfile`, `docker-entrypoint.sh`):

| | Value |
|---|---|
| Container ports | `8080` HTTP, `1883` MQTT, `8083` MQTT over WebSocket, `8883` MQTT over TLS (`EXPOSE`) |
| Listen env | `HTTP_ADDR=:8080`, `MQTT_ADDR=:1883`, `MQTT_WS_ADDR=:8083`, `MQTT_TLS_ADDR=:8883` |
| Database | `SQLITE_PATH=/var/opt/cogitor-iot/lib/platform.db` (default DSN; the setup wizard pre-fills the same path) |
| Volumes | `/var/opt/cogitor-iot/lib`, `/var/opt/cogitor-iot/etc` (`VOLUME`) |
| Health | `HEALTHCHECK` → `GET /healthz` (also answers in setup-wizard mode) |
| Entrypoint | as root: `chown` of `lib/` and `etc/` to uid 1000, then `su-exec platform`; with `--user` it runs the command as is and you own volume permissions |

**Ports:** change the **host** side only (`-p HOST:CONTAINER`). Container ports are fixed by the image; if a host port differs from the container port, tell the platform which port clients must use — `PUBLIC_BASE_URL` for HTTP and `MQTT_PUBLIC_PORT` / `MQTT_WS_PUBLIC_PORT` / `MQTT_TLS_PUBLIC_PORT` for MQTT (shown in device credentials, Settings and MQTT status). Compose and the CI workflow set the MQTT ones automatically.

**Folders:** both bind mounts can be root-owned on the host — the entrypoint hands them to uid 1000 on every start. `config.yml` holds secrets and is written with mode `0600`.

---

## From Docker Hub

The image is published by `.gitea/workflows/release.yml` (see [Docker Hub publishing](#docker-hub-publishing)):

| Tag | Content |
|---|---|
| `darvik80/cogitor-iot:latest` | newest release tag (prerelease tags like `2.1.0-rc1` do not move it) |
| `darvik80/cogitor-iot:X.Y.Z` | release `vX.Y.Z` — pin this in production |

Platforms: `linux/amd64`, `linux/arm64` (Docker picks the right one; Synology on ARM, Raspberry Pi 64-bit work as is).

### docker run

```bash
mkdir -p /srv/cogitor-iot/data /srv/cogitor-iot/etc
docker pull darvik80/cogitor-iot:latest
docker run -d --name cogitor-iot --restart unless-stopped \
  -p 8080:8080 -p 1883:1883 -p 8083:8083 -p 8883:8883 \
  -v /srv/cogitor-iot/data:/var/opt/cogitor-iot/lib \
  -v /srv/cogitor-iot/etc:/var/opt/cogitor-iot/etc \
  darvik80/cogitor-iot:latest
```

Open `http://<host>:8080/setup` and complete the [setup wizard](#first-start--setup-wizard). With other host ports add `-e MQTT_PUBLIC_PORT=…` (and `MQTT_WS_PUBLIC_PORT` / `MQTT_TLS_PUBLIC_PORT`) as in [docker run](#docker-run-1).

### Docker Compose without the repository

Copy the root [`docker-compose.yml`](../../docker-compose.yml) to the host (only the `platform` service is needed) or use this minimal file:

```yaml
services:
  platform:
    image: darvik80/cogitor-iot:${COGITOR_TAG:-latest}
    container_name: cogitor-iot
    restart: unless-stopped
    ports:
      - "${COGITOR_HTTP_PORT:-8080}:8080"
      - "${COGITOR_MQTT_PORT:-1883}:1883"
      - "${COGITOR_MQTT_WS_PORT:-8083}:8083"
      - "${COGITOR_MQTT_TLS_PORT:-8883}:8883"
    environment:
      MQTT_PUBLIC_PORT: ${COGITOR_MQTT_PORT:-1883}
      MQTT_WS_PUBLIC_PORT: ${COGITOR_MQTT_WS_PORT:-8083}
      MQTT_TLS_PUBLIC_PORT: ${COGITOR_MQTT_TLS_PORT:-8883}
    env_file:
      - path: ./platform.env
        required: false
    volumes:
      - ./data:/var/opt/cogitor-iot/lib
      - ./etc:/var/opt/cogitor-iot/etc
```

```bash
docker compose up -d
```

### Synology Container Manager

1. **Registry** → search `darvik80/cogitor-iot` → **Download**, tag `latest` (or a version).
2. In File Station create `docker/cogitor-iot/data` and `docker/cogitor-iot/etc`.
3. **Image** → select it → **Run**:
   - container name `cogitor-iot`, enable **auto-restart**;
   - **Port settings**: local `9083` → container `8080`, `1883` → `1883`, `8083` → `8083`, `8883` → `8883` (TCP);
   - **Volume settings**: `docker/cogitor-iot/data` → `/var/opt/cogitor-iot/lib`, `docker/cogitor-iot/etc` → `/var/opt/cogitor-iot/etc`;
   - **Environment**: `MQTT_PUBLIC_PORT`, `MQTT_WS_PUBLIC_PORT`, `MQTT_TLS_PUBLIC_PORT` = the local ports chosen above (only needed when they differ from the container ports).
4. Open `http://<nas-ip>:9083/setup`.

### Updating a Docker Hub deployment

Data and `config.yml` are on the host folders, so the container can be recreated at any time:

```bash
docker pull darvik80/cogitor-iot:latest
docker rm -f cogitor-iot
docker run …                         # the same command as above
# compose: docker compose pull && docker compose up -d
```

In Container Manager: **Registry** → download the tag again, then stop the container and recreate it from the new image with the same settings (**Action → Reset** on DSM 7.2+, otherwise delete and run again).

To roll back, run the previous `X.Y.Z` tag with the same folders. Database migrations run on start and are forward-only — back up `data/platform.db` and `etc/config.yml` before upgrading across versions.

---

## Docker Compose

From the repository root:

```bash
cp .env.example .env                   # ports, host folders, image name
cp platform.env.example platform.env   # optional: pinned platform settings
docker compose up -d                   # prebuilt image from Docker Hub
docker compose up -d --build           # or: build from this checkout
docker compose --profile nodered up -d # + Node-RED
```

Without a `.env` the defaults below apply, so a bare `docker compose up -d` also works. On a host without the repository, `docker-compose.yml` alone (plus an optional `.env` / `platform.env`) is enough: with no local image Compose pulls `COGITOR_IMAGE`.

`.env` is used for `${…}` substitution only — none of its variables reach the container. The root `.env.example` also lists bare-metal platform variables (`HTTP_ADDR`, `DATABASE_DSN=./data/…`, …); Compose ignores them.

| Variable | Default | Meaning |
|---|---|---|
| `COGITOR_IMAGE` | `darvik80/cogitor-iot:latest` | Image to run (amd64 + arm64); `--build` tags the local build with this name |
| `COGITOR_VERSION` | `dev` | `VERSION` build arg for `--build` |
| `COGITOR_CONTAINER_NAME` | `cogitor-iot` | Container name |
| `COGITOR_HTTP_PORT` | `8080` | Host port → 8080 |
| `COGITOR_MQTT_PORT` | `1883` | Host port → 1883, also `MQTT_PUBLIC_PORT` |
| `COGITOR_MQTT_WS_PORT` | `8083` | Host port → 8083, also `MQTT_WS_PUBLIC_PORT` |
| `COGITOR_MQTT_TLS_PORT` | `8883` | Host port → 8883, also `MQTT_TLS_PUBLIC_PORT` |
| `COGITOR_DATA_DIR` | `./cogitor/data` | Host folder → `/var/opt/cogitor-iot/lib` |
| `COGITOR_ETC_DIR` | `./cogitor/etc` | Host folder → `/var/opt/cogitor-iot/etc` |
| `NODERED_PORT` | `1880` | Node-RED host port (profile `nodered`) |

Changes to `.env` apply on the next `docker compose up -d` (Compose recreates the container when ports, volumes or environment differ).

`platform.env` is passed with `env_file` and is optional. Every variable in it **overrides** `config.yml` from the setup wizard, so keep only what you want to pin (`PUBLIC_BASE_URL`, `BROKER_HOST_PUBLIC`, `JWT_SECRET`, `DATABASE_*`, `MQTT_TLS_*`, …) and never leave a variable with an empty value — an empty variable still counts as set and hides the `config.yml` value.

---

## docker run

```bash
docker build -t cogitor-iot .
docker run -d --name cogitor-iot --restart unless-stopped \
  -p 8080:8080 -p 1883:1883 -p 8083:8083 -p 8883:8883 \
  -v "$PWD/cogitor/data:/var/opt/cogitor-iot/lib" \
  -v "$PWD/cogitor/etc:/var/opt/cogitor-iot/etc" \
  cogitor-iot
```

Different host ports, e.g. HTTP on 9083 and MQTT on 11883:

```bash
docker run -d --name cogitor-iot --restart unless-stopped \
  -p 9083:8080 -p 11883:1883 -p 8083:8083 -p 8883:8883 \
  -e MQTT_PUBLIC_PORT=11883 \
  -e PUBLIC_BASE_URL=http://192.168.1.22:9083 \
  -e BROKER_HOST_PUBLIC=192.168.1.22 \
  -v /srv/cogitor/data:/var/opt/cogitor-iot/lib \
  -v /srv/cogitor/etc:/var/opt/cogitor-iot/etc \
  cogitor-iot
```

The binary does not read `.env` files; use `-e VAR=…` or `--env-file <file>`.

- Setup wizard (first start): `http://<host>:<HTTP port>/setup`
- MQTT: `mqtt://<host>:<MQTT port>`, WS: `ws://<host>:<WS port>/`, TLS: `mqtts://<host>:<TLS port>` (only when cert/key are configured)

---

## Configuration

Priority: **OS env → `./config.yml` (= `/opt/cogitor-iot/config.yml`, not on a volume) → `/var/opt/cogitor-iot/etc/config.yml`**. Full variable list — [11-operations.md](11-operations.md#configuration).

### First start — setup wizard

With an empty database the container serves the **setup wizard** on the HTTP port (`/setup`, API `/api/v1/setup/*`) — there is no default admin login and `ADMIN_*` variables are ignored. Details: [Operations → setup wizard](11-operations.md#first-start-setup-wizard).

- Keep the SQLite DSN pre-filled in step 1 (`/var/opt/cogitor-iot/lib/platform.db`) — it is on the data volume.
- The wizard writes `config.yml` to `/var/opt/cogitor-iot/etc/config.yml` (the etc volume) and continues starting the platform; the next container start reads it from there.
- In step 7 enter the **host-side** public URL and broker host (e.g. `http://192.168.1.22:9083`, `192.168.1.22`).
- Setup endpoints are unauthenticated: run the wizard from a trusted network.

### MQTT TLS

Put the files into `<host etc dir>/certs/mqtt/` (or let the wizard generate them into `/var/opt/cogitor-iot/etc/certs/mqtt`) and set `MQTT_TLS_CERT` / `MQTT_TLS_KEY` (paths inside the container: `/var/opt/cogitor-iot/etc/certs/mqtt/…`). See [05-mqtt-tls.md](05-mqtt-tls.md).

---

## Synology NAS + Gitea CI

`.gitea/workflows/deploy.yml` with `target=docker` runs **only on workflow_dispatch** — a push to `master` builds and tests, it no longer recreates a container. The first step refuses to continue unless the `confirm` input repeats the container name, so a mis-clicked run button cannot touch the host. Then, in one job on the NAS runner (the image is built where the container runs):

1. Prints the effective settings (handy to check that variables were picked up).
2. Builds `localhost/<container>:latest` and `localhost/<container>:<version>` with `--pull`, `VERSION` (from `version.txt`), `COMMIT` (short SHA) and `BUILDPLATFORM` set to the host's own architecture — the toolchain stages must not fall back to the Dockerfile default here.
3. Recreates the container with `--restart unless-stopped`, publishing all five ports and mounting `<COGITOR_HOST_DIR>/data` → `/var/opt/cogitor-iot/lib`, `<COGITOR_HOST_DIR>/etc` → `/var/opt/cogitor-iot/etc`. Docker creates missing host folders.
4. Waits until the container healthcheck reports `healthy` (up to 2 min, stops early on `unhealthy`), rechecks after 30 s, otherwise prints the last 100 log lines and fails.
5. Prunes dangling images.

Runs are serialized per target (`concurrency`), so two quick runs never race on `docker rm` / `docker run`. The job uses `runs-on: ubuntu-latest` — that label must point to the runner on the Docker host itself.

Why the image is built here instead of pulled: the NAS deployment is the one that runs most often, and building from the checked-out ref keeps it independent of Docker Hub availability. `release.yml` publishes the same `Dockerfile` to the Hub for every other host.

**Runner requirement.** Recent Gitea runner versions give container jobs a Docker *proxy* instead of the daemon socket and remove everything created through it when the job ends. The job then succeeds, but the log ends with `removing container cogitor-iot the job left behind` and the container is gone (the image stays). Mount the real socket in the runner's `config.yaml` and restart the runner:

```yaml
container:
  options: -v /var/run/docker.sock:/var/run/docker.sock
  valid_volumes:
    - /var/run/docker.sock
```

This applies to every job on that runner: containers they start are no longer removed automatically, as with older runner versions.

Override anything with **repository variables** (Settings → Actions → Variables), no file edits needed. Variables are read when a run starts: after changing one, re-run the workflow (**Run workflow** / workflow_dispatch) to apply it. When you change `COGITOR_CONTAINER_NAME`, remove the old container by hand (`docker rm -f <old name>`) — otherwise it keeps the host ports and the new one fails to start.

| Variable | Default | Meaning |
|---|---|---|
| `COGITOR_CONTAINER_NAME` | `cogitor-iot` | Container and image name |
| `COGITOR_HTTP_PORT` | `9083` | Host port → 8080 |
| `COGITOR_METRICS_PORT` | `9102` | Host port → 9102 (`/metrics`) |
| `COGITOR_MQTT_PORT` | `1883` | Host port → 1883 (+ `MQTT_PUBLIC_PORT`) |
| `COGITOR_MQTT_WS_PORT` | `8083` | Host port → 8083 (+ `MQTT_WS_PUBLIC_PORT`) |
| `COGITOR_MQTT_TLS_PORT` | `8883` | Host port → 8883 (+ `MQTT_TLS_PUBLIC_PORT`) |
| `COGITOR_HOST_DIR` | `/volume1/docker/cogitor-iot` | Contains `data/` and `etc/` |
| `PUBLIC_BASE_URL`, `BROKER_HOST_PUBLIC`, `MQTT_WS_PUBLIC_URL`, `TIMEZONE` | — | Passed as `-e` only when set; otherwise `config.yml` applies |
| `DOCKER_API_VERSION` | `1.43` | Docker client API version (Synology's daemon rejects newer ones) |

Dashboard: `http://<nas-ip>:9083` · MQTT: `<nas-ip>:1883`.

### Docker Hub publishing

Deploying the published image: [From Docker Hub](#from-docker-hub).

`release.yml` builds the same `Dockerfile` with buildx + QEMU on the `devops.local` runner. The Node and Go stages are pinned to `--platform=$BUILDPLATFORM`, so the bundle and the binary are produced once on the builder's own architecture and QEMU only assembles the final Alpine layer per target. The version comes from the tag, and `version.txt` has to equal it — otherwise the run stops before building, so an image and a `.deb` can never disagree.

| Trigger | Tags pushed |
|---|---|
| push of tag `vX.Y.Z` | `X.Y.Z`, plus `latest` unless the tag carries a prerelease suffix |
| workflow_dispatch (any branch) | none — build only |

A push to `master` publishes nothing: the rolling Hub `latest` used to move with it, so a merge that broke afterwards could still be pulled by another host.

Secrets: `DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN` (Hub access token). Variables: `DOCKERHUB_IMAGE` (default `darvik80/cogitor-iot`), `DOCKER_PLATFORMS` (default `linux/amd64,linux/arm64`; arm64 needs a runner allowed to run privileged QEMU/binfmt — set `linux/amd64` if it is not). The Hub repository under the new name does not exist yet (older images are `darvik80/iot-platform`); the first release tag creates it on push.

### Manual rebuild

```bash
export DOCKER_API_VERSION=1.43
docker build -t localhost/cogitor-iot:latest .
docker rm -f cogitor-iot || true
docker run -d --name cogitor-iot --restart unless-stopped \
  -p 9083:8080 -p 1883:1883 -p 8083:8083 -p 8883:8883 \
  -v /volume1/docker/cogitor-iot/data:/var/opt/cogitor-iot/lib \
  -v /volume1/docker/cogitor-iot/etc:/var/opt/cogitor-iot/etc \
  localhost/cogitor-iot:latest
```

---

## Updating

Data lives in the host folders, so recreating the container is safe:

```bash
docker compose pull && docker compose up -d      # compose, Docker Hub image
docker compose up -d --build                     # compose, local build
# or: docker build … && docker rm -f cogitor-iot && docker run … (same arguments)
```

Back up `data/platform.db` (stop the container first, or run `sqlite3 platform.db ".backup out.db"` on the host — the image has no `sqlite3`) and `etc/config.yml` before major upgrades.

---

## Verification

```bash
docker ps --filter name=cogitor-iot          # STATUS shows (healthy)
docker logs -f cogitor-iot
curl -fsS http://localhost:<HTTP port>/healthz
curl -fsS http://localhost:<HTTP port>/readyz     # 503 until MQTT is up; "setup" in wizard mode
docker exec cogitor-iot ls -l /var/opt/cogitor-iot/lib /var/opt/cogitor-iot/etc
```

---

## Port 1883 conflict

If another broker uses 1883 on the host, publish MQTT on another host port: `COGITOR_MQTT_PORT=1884` (compose / Gitea variable) or `-p 1884:1883 -e MQTT_PUBLIC_PORT=1884` (`docker run`). Devices then connect to `mqtt://<host>:1884`, and the platform shows that port in device credentials.

---

## Node-RED (optional)

Service `nodered` in `docker-compose.yml`, started with `--profile nodered`:

- image `nodered/node-red:4.0`, container `cogitor-nodered`, port `${NODERED_PORT:-1880}:1880`
- `extra_hosts: host.docker.internal:host-gateway`
- env `NODERED_CREDENTIAL_SECRET` (default `cogitor-nodered-dev`), `MQTT_BROKER_HOST` (default `platform` — the compose service; for a platform outside compose use `host.docker.internal`, Podman `host.containers.internal`, or its LAN IP), `ACCOUNT_SLUG`
- bind mounts `./deploy/nodered/data:/data`, `./deploy/nodered/settings.js`, `./deploy/nodered/flows.json`, `./deploy/nodered/entrypoint.sh`

`MQTT_BROKER_HOST` is baked into `deploy/nodered/data/flows.json` on the first start only; to change it later, edit the broker node in Node-RED or delete that file. The flow template connects to port 1883 of `MQTT_BROKER_HOST`; with `MQTT_BROKER_HOST=platform` that is the container port, regardless of `COGITOR_MQTT_PORT`. Node-RED has no dedicated MQTT credentials — register it as an **external plugin** in the dashboard and use the returned `extplg_…` user/password. Automation setup — [06-automation.md](06-automation.md).

---

## Port summary

| Host port (default) | Container port | Protocol | Purpose |
|---|---|---|---|
| `COGITOR_HTTP_PORT` (8080 compose / 9083 CI) | 8080 | HTTP | Dashboard + API (+ setup wizard on first start) |
| `COGITOR_MQTT_PORT` (1883) | 1883 | MQTT TCP | Devices |
| `COGITOR_MQTT_WS_PORT` (8083) | 8083 | MQTT WS | Devices (WebSocket) |
| `COGITOR_MQTT_TLS_PORT` (8883) | 8883 | MQTT TLS | Devices (TLS; listener only when cert/key configured) |
| `NODERED_PORT` (1880) | 1880 | HTTP | Node-RED (optional) |

VPS (systemd): [12-deploy-vds.md](12-deploy-vds.md).
