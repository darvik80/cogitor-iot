# Changelog

All notable changes to Cogitor-IoT are documented in this file.

## [3.0.0] - 2027-01-02

### Added
- **External plugin discovery over the rules bus.** A registered external plugin can now ask the platform what exists, using only its MQTT credentials: it publishes a JSON envelope to `{prefix}/commands/{account_slug}/_platform/{plugin_id}/discovery` and gets one QoS 1 reply on `{prefix}/events/{account_slug}/_platform/{plugin_id}/discovery/reply`. Methods: `platform.hello` (contract `1`, limits, bus topics), `platform.list_devices` (filter/sort, cursor paging, reported `features` projection), `platform.get_device` (full `reported`/`desired`, declared methods, connection info), `platform.list_products`, `platform.list_methods` (`schema`, or `live` `rpc-list` fetched over the air with a 30 s per-device cache, `auto` falling back to the schema with a `degraded` reason) and `platform.invoke_rpc` (`wait: false` queues with `accepted: true`, calls carry `correlation_id = "extplg:{plugin_id}"`). `_platform` is a reserved pseudo-product that real IDs (first char `[a-zA-Z0-9]`) can never collide with, `_self` is accepted as the plugin id, and the reply topic is always derived from the authenticated `extplg_{slug}_{plugin_id}` username, so the existing account-scoped ACL is enough — no new credentials, tokens or permissions, and other accounts' devices answer `unknown_device`. List frames are trimmed to a 64 KiB budget with the cursor advanced past dropped items so paging has no gaps; jobs run on a 2-worker pool with a 64-slot queue (`overloaded`) and a per-plugin token bucket of 10 req/s burst 20 (`rate_limited`). The registration response (`POST /api/v1/plugins/external`) gains a `discovery` block with the contract version, both topics and the method list. Reference with request/response examples and a Python client: `docs/en/20-external-plugin-discovery.md`, `docs/ru/20-external-plugin-discovery.md`; `08-external-plugins.md` marks `platform.invoke_rpc` / `platform.get_device` as implemented over the bus while the HTTP JSON-RPC endpoint stays planned.

### Changed
- **Disk layout follows the service-account rule (`cogitor-net` playbook).** The `.deb`, `deploy/remote-deploy.sh` and the container now share one layout: a root-owned application under `/opt/cogitor-iot` (binary `/opt/cogitor-iot/bin/cogitor-iot`, `etc/config.yml.example`, optional operator `.env`) and service state under `/var/opt/cogitor-iot` owned by `cogitor-iot` — `lib` 0700 (`platform.db`, firmware, avatars), `etc` 0700 (wizard `config.yml`, `certs/mqtt/`), `log` 2750 root:`cogitor-iot` with `cogitor-iot.log` 0640 opened by the unit (`StandardOutput=append:`, rotated by logrotate `copytruncate`). The service user is created in `postinst` (`--home /nonexistent`, no login shell) and removed on `purge`, the unit adds `UMask=0027` and `ProtectHome=true`, `/usr/lib/tmpfiles.d/cogitor-iot.conf` recreates the directories at boot, and the package `Depends: adduser`. Defaults moved with it: `SQLITE_PATH`, the wizard DSN default and cert dir are `/var/opt/cogitor-iot/...`; `config.yml` is looked up in `./config.yml` then `/var/opt/cogitor-iot/etc/config.yml`; Docker volumes and compose defaults map to `/var/opt/cogitor-iot/{lib,etc}` with fixed uid/gid 1000 and no home directory. Docs (EN/RU), READMEs, diagrams and `12-deploy-vds.md` describe the single layout; `11-operations.md` names `/var/opt/cogitor-iot/log/cogitor-iot.log`.
- **Dashboard logo is the brand raster artwork.** The sidebar, login and setup pages render `web/public/logo-mark.png` (the chip "C" regenerated from the brand image in the same style, transparent) beside the HTML wordmark, and the browser tab uses PNG favicons `favicon.png` / `favicon-32.png` / `favicon-16.png` on a dark rounded tile so the neon mark stays legible on light browser chrome. The redrawn `favicon.svg` is gone.

### Upgrade notes
- **Pre-3.0 hosts are refused, not migrated.** `preinst` stops when `/opt/cogitor-iot/lib`, `/opt/cogitor-iot/etc/certs`, `/opt/cogitor-iot/etc/config.yml` or `/var/log/cogitor-iot` still hold data and prints the recipe: back up `/opt/cogitor-iot`, `dpkg --purge cogitor-iot`, install this package, copy `lib/.` to `/var/opt/cogitor-iot/lib/`, `config.yml` and `certs/` to `/var/opt/cogitor-iot/etc/`, rewrite `/opt/cogitor-iot/lib` → `/var/opt/cogitor-iot/lib` and `/opt/cogitor-iot/etc/certs` → `/var/opt/cogitor-iot/etc/certs` inside `config.yml`, `chown -R cogitor-iot:cogitor-iot /var/opt/cogitor-iot/lib /var/opt/cogitor-iot/etc`, restart. `purge` keeps `/var/opt/cogitor-iot/{lib,etc,log}` and prints the `rm -rf` command to remove them.
- Docker: recreate the container; host folders mounted at `/var/opt/cogitor-iot/lib` and `/var/opt/cogitor-iot/etc` reuse the old `/opt/cogitor-iot/{lib,etc}` contents, `config.yml` paths must be edited, and the container user is now uid/gid 1000 (`cogitor-iot`), so re-`chown` bind mounts if the old uid differed.

## [2.0.0] - 2026-12-27

### Changed
- **Rebrand to Cogitor-IoT.** The product is Cogitor-IoT on every surface: Go module `cogitor-iot` (was `cogitor-iot-platform`), entry point `cmd/cogitor-iot`, default `PLATFORM_NAME=Cogitor-IoT`, mail sender/subject prefix, dashboard wordmark, READMEs, docs (EN/RU) and diagrams. New logo: `docs/images/logo.png`, `docs/images/logo-mark.png`, and a redrawn `web/public/favicon.svg` (chip "C" with a hexagon core) used by the sidebar, login page and browser tab.
- **Debian package** is `cogitor-iot` and installs under `/opt/cogitor-iot` (`bin`, `etc/certs`, `lib`): service user and group `cogitor-iot`, unit `cogitor-iot.service`, logs `/var/log/cogitor-iot/platform.log`, rotation `/etc/logrotate.d/cogitor-iot`, artifact `cogitor-iot_<version>_amd64.deb`.
- **Container** is `darvik80/cogitor-iot` with the same `/opt/cogitor-iot/{bin,etc,lib}` layout, runtime user `cogitor-iot` and default container name `cogitor-iot`. The compatibility symlinks the entrypoint used to create for the old `/data` and `/etc/iot-platform` paths are gone.
- **Extensions tab follows the device's own feature tokens.** `reported.features: ["extensions"]` still brings the list, install, transport and config UI; `["rpc"]` alone now opens the tab with the console, so firmware that answers `cmd` but ships no extension manager is no longer hidden. `deviceFeatures()` in `web/src/components/extensions/codec.ts` derives the two flags — the `extensions` contract includes `cmd`, so such a device gets the console too — and `protocol.test.mjs` pins every combination.
- **Compose and environment** substitution variables are `COGITOR_*` (`COGITOR_IMAGE`, `COGITOR_CONTAINER_NAME`, `COGITOR_HTTP_PORT`, `COGITOR_METRICS_PORT`, `COGITOR_MQTT_*_PORT`, `COGITOR_DATA_DIR`, `COGITOR_ETC_DIR`, `COGITOR_VERSION`), with default host folders `./cogitor/{data,etc}`. Platform settings (`HTTP_ADDR`, `PUBLIC_BASE_URL`, `SMTP_*`, …) are unchanged. PostgreSQL examples use the `cogitor_iot` database.
- **Multi-arch image build no longer emulates the toolchain.** The `web` and `build` stages are pinned to `FROM --platform=$BUILDPLATFORM` and Go cross-compiles with `GOARCH=$TARGETARCH`, so the dashboard bundle and the binary are produced once on the builder's own architecture instead of under QEMU once per target: an emulated `npm run build` measured 16 min in CI, and the emulated Go compile passed 30 min without finishing, against 3.5 min native. `ARG BUILDPLATFORM=linux/amd64` and a `dpkg --print-architecture` fallback keep the same file buildable with the legacy builder, which does not define those variables; the NAS deploy step passes the host's own platform explicitly instead of relying on that fallback, and arm64 stays the job of the buildx runner in `release.yml`.
- **Gitea pipelines are split by responsibility.** `.gitea/workflows/` is now `ci.yml` (merge request or push to `master` / `v*`: `make vet`, `make test`, dashboard lint + `node --test` + production build, and a `.deb` build — with no publish and no deploy rights), `release.yml` (tag `vX.Y.Z`: one build of the `.deb` and of the multi-arch image, then the package registry, Docker Hub and the Gitea Release; a manual run builds without publishing), `deploy.yml` (`workflow_dispatch` only, `target=docker|vds`, and a `confirm` input that has to repeat the container name or the deploy host) and a hardened `prd.yml`. A push to `master` no longer installs a `.deb` on the VPS, recreates the NAS container and moves Docker Hub `latest` — one merge used to be three simultaneous releases, none of them tested: no workflow ran `go test`, `node --test` or `go vet`. The release version is the tag and must equal `version.txt`, the VPS deploy installs the artifact that was published instead of building a new one, reads its `dpkg-deb -f` fields (`Package`, `Version`, `Architecture`) before the file reaches the host, and it waits for `systemctl is-active` plus `/healthz` before calling itself ok. `make check` runs the same gates locally (`vet`, `test`, `web-check` added; `deb/build.sh` builds through `make build-linux`), the Go toolchain comes from `go.mod`, and the instance URLs and package coordinates moved from literals into variables. `docs/{en,ru}/11-operations.md` documents the four workflows; `12-deploy-vds.md` no longer describes the long-removed `deploy-vds.yml` and its stale Go-version note.

### Fixed
- **Account settings ran its hooks conditionally.** `AccountSettingsPage` returned `<Navigate>` for a non-admin before its `useEffect`, so the hook order changed whenever the active membership switched — the one `react-hooks(rules-of-hooks)` error in the dashboard, and the reason a lint gate could not be added. The loaders are now stable callbacks, the effect checks the role itself, and the redirect happens after every hook.
- **Firmware is stored beside the database.** `OTA_DIR` was shipped as the relative `./data/firmware`, and both it and `DATA_DIR` were resolved against the process working directory — read-only under systemd (`WorkingDirectory=/opt/cogitor-iot`, `ProtectSystem=strict` with only `{etc,lib,/var/log}` writable) and not the mounted volume in Docker. Uploading an image failed with `mkdir data: permission denied`; avatars follow `DATA_DIR` and broke the same way whenever the DSN was relative. A relative `OTA_DIR` is now joined onto `DATA_DIR`, `DATA_DIR` defaults to the directory of the SQLite file (the packaged `/opt/cogitor-iot/lib` when the database is a server), and the templates leave `OTA_DIR` unset so the default applies. `TestFirmwareDir` and `TestLoadFirmwareBesideDatabase` pin the semantics; the mkdir error names the directory and the two variables that can move it.

### Upgrade notes
- Renaming is not an in-place upgrade: the new package does not replace `iot-platform`. Stop and purge the old one, move `/opt/iot-platform/{lib,etc}` to `/opt/cogitor-iot/`, `chown -R cogitor-iot:cogitor-iot /opt/cogitor-iot /var/log/cogitor-iot`, then install the new .deb and enable `cogitor-iot.service`.
- Docker: recreate the container from the new image with volumes at `/opt/cogitor-iot/lib` and `/opt/cogitor-iot/etc`; the host directories keep their contents. `config.yml` values that still point at `/opt/iot-platform/...` must be edited.
- Firmware upload needs no setting: leave `ota_dir`/`OTA_DIR` out of `config.yml` and the images land in `{DATA_DIR}/firmware`, next to the database. A host that already has `ota_dir: "./data/firmware"` now writes to `{DATA_DIR}/data/firmware` — still writable, but remove the line unless the images must live elsewhere. Hosted images are addressed by their download token, not by a stored path, so an image uploaded while the platform ran from a different directory has to be moved into the new one or re-uploaded.
- CI needs the renamed Gitea secrets and variables before the next `master` push: `IOT_DEPLOY_SSH_KEY`/`_HOST`/`_USER` → `COGITOR_DEPLOY_*`, and `IOT_CONTAINER_NAME`/`IOT_HTTP_PORT`/`IOT_METRICS_PORT`/`IOT_MQTT_*_PORT`/`IOT_HOST_DIR` → `COGITOR_*`. The Docker Hub repository has to be renamed (or `DOCKERHUB_IMAGE` set) before `release.yml` pushes the image; `darvik80/cogitor-iot` does not exist yet, so the first `v*` tag creates it.
- Deploying is now a separate manual step. After the split, a `master` push or a tag installs nothing: run `Deploy` → `target=vds` with the published version and the host typed into `confirm`, or `target=docker` with the container name. The VPS path reads the `.deb` from the `cogitor-products` registry, so the version must have been released (`release.yml` on a tag) before it can be deployed. No new secrets are required — `DEB_GITEA_TOKEN` was already used for publishing.

## [1.12.2] - 2026-12-24

### Added
- **Resend mail transport**: `EMAIL_MODE=resend` sends verification and invitation mail plus monitoring alert email through the Resend API, so a host with no outbound SMTP relay still delivers mail — `RESEND_API_KEY` plus a verified `RESEND_FROM` replace `SMTP_*`, and `RESEND_FROM` is the sender for alerts. The Resend client lives in `internal/mail` and posts to the fixed endpoint `https://api.resend.com/emails` with the mandatory `User-Agent`, refuses redirects (the bearer key never reaches another host) and maps failures to fixed, non-reflective copy; response bodies and transport errors are never persisted. Account mail sends **no** `Idempotency-Key`, so a repeated invitation always delivers a fresh link; monitoring alerts reuse one `Idempotency-Key` per outbox row, so a retry after an ambiguous timeout cannot send the same alert twice. Quota exhaustion, a suspended or restricted key and an unverified sender are recorded as permanent failures. Subject and both body parts are built once in `mail.AlertEmail`, so a recipient reads the same alert whether it arrived over SMTP or the API. A mode without both values degrades to `log`, reported by the startup line `email_mode=`; the setup wizard has no Resend step but preserves an existing choice when it rewrites `config.yml`.
- **MCP OTA tools**: `register_firmware` (firmware by download URL), `upload_firmware` (file bytes base64-encoded in `content_base64`, max 32MB stored and served by the platform), `notify_firmware` (starts jobs on every enabled device of the firmware's product or on one device; skips disabled devices and devices already on the version unless `force`) and `delete_firmware` (image plus its OTA jobs), alongside the existing `list_firmware`, `start_ota`, `list_ota_jobs` and `cancel_ota`. All are account-scoped; write tools require operator or admin and are audited as `mcp`. The `/mcp` request body limit is raised from the SDK default of 4MB so a 32MB image fits base64-encoded.

### Changed
- **One email channel kind**: monitoring notification channels are now `email` and `telegram` only. For email, both the transport (SMTP or Resend) and the sender (`SMTP_FROM` or `RESEND_FROM`) come from the platform mail configuration (`EMAIL_MODE`), exactly as account mail already works; a channel stores just a recipient address and never a sender or API key. The earlier preview `kind: "resend"` — which carried a verified sender and the API key on the channel — is removed from the API, dashboard (EN/RU), validation and docs; `POST`/`PUT` reject unknown kinds and a `sender` field. Migration `013_unify_email_channel.sql` converts stored `resend` rows to `email`, clears their stored secret and drops the `sender` column (SQLite rebuild, PostgreSQL `ALTER TABLE` + `DROP COLUMN`); `012_resend_channel.sql` stays in place because the branch had already been deployed as a preview. With `EMAIL_MODE=log` or a mode missing its required values, email alert delivery fails instead of being marked sent.
- **Device applets are now extensions.** The word described a browser-plugin fantasy — an app store with sandboxing and signing, which the feature never had — while what a device actually reports is a set of configured, remotely updatable capabilities of its firmware. Renamed consistently across dashboard, in-app docs, README and protocol docs (EN/RU): the tab is **Extensions** (`?tab=extensions`), the components live in `web/src/components/extensions/*`, and the device-facing names follow. **This is a wire change with no compatibility shim**: the RPC methods are `extension` and `extension-config` (was `applet`, `applet-config`) and the feature token is `features: ["extensions"]` (was `["applets"]`). `install-*`, `source-*`, `config-set` and `cmd` were already name-neutral and are unchanged, and the platform stores nothing about extensions, so there is no migration.
- **Startup migrations hold one connection**: `migrate` now runs the whole set on a pinned connection instead of going through the pool. `PRAGMA foreign_keys=OFF` is per-connection, and a rebuild migration needs it to drop a table that other tables reference — the engine used to set it on whichever connection the pool handed back, which worked only because an idle pool returns the same one. Since 1.12.1 the SQLite pool is four connections wide, so the pragma now reaches the connection that actually runs the transaction. `TestMigrateResendChannelRebuild` runs at that production pool size and keeps a `monitoring_deliveries` child row across the rebuild, because a pragma that failed to apply would cascade-delete such a row instead of raising an error; `TestMigrateUnifyEmailChannelConvertsResendRows` covers the 012→013 conversion of stored channels.

### Fixed
- **Operations docs**: the SQLite row still claimed a single connection, contradicting the 1.12.1 reader pool and the same file's own `DATABASE_MAX_OPEN_CONNS` paragraph. It now states `synchronous(NORMAL)`, the reader pool and the application-level writer gate.

### Upgrade notes
- Migration `013_unify_email_channel.sql` runs on startup: it converts any preview `kind: "resend"` channels to `kind: "email"` and removes their per-channel sender and API key. After that, configure mail once on the platform: `EMAIL_MODE=resend` with both `RESEND_API_KEY` and `RESEND_FROM` delivers account mail and email alerts through the Resend API (verify the sending domain); `EMAIL_MODE=smtp` uses SMTP for both. With `EMAIL_MODE=log`, email alerts fail delivery; Telegram remains the only channel with its own secret.
- 1.12.1 was never tagged, so this release carries the 1.12.1 hotfix set as well — its upgrade notes apply to the install from 1.12.0.
- Firmware has to be rebuilt to match the renamed device contract: a device still reporting `features: ["applets"]` shows no Extensions tab and receives no `extension` calls, so it keeps working as a plain device and silently loses the capability UI rather than breaking. Nothing else in the install changes; no migration runs for it.

## [1.12.1] - 2026-12-12

Hotfix release for the platform stall observed on the 512 MB production droplet: one SQLite connection shared by REST reads, telemetry ingest, audit writes and the alert evaluator turned every dashboard refresh into queue time.

### Fixed
- **Database pool**: `DATABASE_MAX_OPEN_CONNS` / `DB_MAX_OPEN_CONNS` is now applied instead of being parsed and dropped. SQLite defaults to 4 connections (WAL readers run in parallel), PostgreSQL to 8 open / 2 idle. SQLite on `:memory:` stays pinned to one connection, where a pool would hand each caller a separate empty database.
- **Single writer on SQLite**: statements that may write (`Exec`, `Begin`) pass through an application-level writer gate, so widening the pool does not produce concurrent write attempts; SELECTs stay lock-free. A transaction releases the gate exactly once, which keeps the deferred-`Rollback`-after-`Commit` pattern used across the services from deadlocking.
- **Write durability vs. latency**: SQLite opens with `synchronous(NORMAL)`, the documented pairing for WAL. Committed transactions survive an application crash; a commit no longer fsyncs, which is what made the writer crawl on cloud disks.
- **RPC waits**: a caller-supplied `timeout_ms` is clamped to `RPC_MAX_TIMEOUT_MS` (default 300 s) instead of parking a goroutine and a `pending` row for as long as the client asks. An abandoned caller (client disconnect, HTTP write deadline) now releases the wait through its request context — the MCP bridge previously discarded it — and the call stays `pending` so a late device reply still closes it.
- **Dashboard load**: the device detail page refetched three queries on every telemetry sample, status flip, broker event and OTA progress message of *any* device in the account. Events are now filtered to the device being viewed and batched; the OTA page keeps its event-driven refresh but batches it too. Both pages fall back to polling only while the WebSocket is down.

### Added
- **Runtime profiling**: `METRICS_PPROF=true` serves `/debug/pprof/` on the scrape listener, so CPU, heap and goroutine profiles can be taken on a 512 MB host without opening another port. Off by default.

### Changed
- `HTTP_SLOW_REQUEST_MS` (default `2000`): requests at or above this latency are logged at WARN as `slow request`, so a saturated database is visible in `web.log` without a metrics scrape.
- Rules-bus fan-out and internal inline publishes are logged at DEBUG instead of INFO (~41 k lines per 32 h on the production instance). The Transport page event feed is unchanged.

## [1.12.0] - 2026-12-06

### Added
- **CoAP transport**: embedded CoAP server on UDP (`COAP_ADDR`, default `:5683`) and DTLS PSK (`COAP_DTLS_ADDR`, default `:5684`), with JSON and CBOR payloads. Devices post telemetry, attributes, events, logs, status, NTP and RPC replies; downlinks are pushed with Observe (RFC 7641) or fetched by polling for sleepy devices. Configuration: `COAP_ENABLED`, `COAP_IDLE_TIMEOUT_SEC`, `COAP_PUBLIC_PORT`, `COAP_DTLS_PUBLIC_PORT`. See [CoAP protocol](docs/en/18-coap.md).
- **Transport page**: one navigation item with **MQTT** and **CoAP** tabs (`/transport?tab=mqtt|coap`). `/mqtt` and `/coap` redirect to the matching tab. The CoAP tab shows listener status, active devices and CoAP events.
- **DTLS PSK credentials**: the credentials dialog, `create_device` and `rotate_device_token` (MCP) return a DTLS block (PSK identity, key, ports, `coaps` URI).
- **MCP tools**: `get_coap_status`, `list_events`, `list_logs`, `list_firmware`, `start_ota`, `list_ota_jobs`, `cancel_ota`. All are account-scoped; write tools require operator or admin and are audited.
- **Device list**: server-side paging and sortable columns; filters for product, device group, status, transport, tag and last seen; bulk enable and disable; transport badges. `GET /api/v1/devices` accepts `limit`, `offset`, `sort`, `dir`, `group_id`, `transport`, `tag`, `stale_secs` and returns `X-Total-Count`.
- **Audit log**: `from`/`to` range, free-text search (`q`), "load more" and CSV export of loaded rows. `GET /api/v1/audit-log` accepts `offset`, `user_id`, `from`, `to`, `q` and returns `X-Total-Count`.
- **Failed sign-in auditing**: `login_failed` and `login_blocked` entries in the audit log. Passwords are never stored.
- **Light theme**: switch between Dark, Light and Auto (system) in the user menu, or toggle Dark/Light from the top bar. Preference is persisted in `localStorage` without flash on reload.
- **Docs**: CoAP connection section, Transport monitoring and Applets in the in-app documentation; CoAP diagnostics and Applets in the README; refreshed architecture diagram and dashboard screenshots (including Applets list and console).
- **Applets tab**: shown when the device reports `features: ["applets"]`. Unified **List / Console / Install** chrome for ESP32 and STM32 (embed-framework). List shows state, RAM and references with start, stop, restart and remove; Details edits nested `manifest.properties` (objects/arrays via PluginForm) and autostart (`applet-config` `set`); Lua source editor when `manifest.ui` has panel `editor` or `lang=lua` (`source-put` / `source-get`, ≤ 16 KiB, 192-byte chunks). Install and update of `.app` / `.json` over RPC with progress and cancel. Operator console (`cmd`) accepts wire `data.text` / `data.reply` and state aliases (`running`/`stopped`, `enabled`/`disabled`). Embed devices also expose transport switch, create/destroy for builtins, and kind/language; config writes are capped (STM32 127 B, embed 2 KiB). Read-only when offline or the role is viewer.
- **Per-component log files**: `LOG_DIR` writes `web.log` (HTTP access), `mqtt.log` (broker) and `platform.log` (everything else) next to stdout. Each file rotates at 50 MiB and keeps 5 backups.
- **Device groups**: the page lists member devices for each group, and product and tag groups resolve their members.
- **Mobile tables**: data tables render as cards below 768 px, with each cell labelled by its column header.
- **DTLS PSK per device**: opt-in `dtls_psk` on device create and token rotation issues a separate 32-byte PSK (64 hex characters), returned in the credentials. Devices without it keep the token-derived key, so existing STM32 firmware is unaffected. Migration `010_dtls_psk.sql`.

### Changed
- **Automation**: the packaged / embedded Node-RED editor is removed from the platform shell. Use an external Node-RED (or other plugin) over the MQTT rules bus with **Settings → External plugins** credentials (`extplg_…`). Optional Compose profile `nodered` remains for a sidecar.
- **CoAP presence**: `COAP_IDLE_TIMEOUT_SEC` default is now `180` (was `120`). An Observe registration no longer keeps a silent device online. The device goes `offline` after 180 seconds without any message from it.
- **Navigation**: sidebar items are grouped under visual section headings with icons (`Devices`, `Monitoring`, `Administration`); `Docs` moved to the top bar next to the theme toggle and user menu; page-header docs links were removed for consistency.
- **Account page**: `Users` is merged into **Account** (`/settings/account`) with `Members`, `Invitations` and `Integrations` tabs, account info shown as summary cards above the tabs, `/users` redirecting to `/settings/account?tab=members`, and a direct Account link in the top-right user menu.
- **Device page**: the MQTT and CoAP endpoint rows in the connection card are replaced by a link to Settings, which lists the broker, WebSocket, CoAP and DTLS endpoints. The CoAP observers list is no longer shown on the device page; it stays on Transport → CoAP.
- **Settings**: the header shows platform, connectivity and sign-in settings as cards instead of a monospace dump.
- **Events**: date-range filter, "load older" and a refresh that merges new rows instead of replacing the list.
- **Transport tabs**: both panels stay mounted and a hidden panel does not poll, so switching tabs no longer flashes empty values.
- **Database**: migration `009_perf_indexes.sql` replaces the single device status index with `(product_pk, status)`, drops a redundant audit index and adds indexes for retention deletes, account feeds, monitoring ranges, credential history and OTA lookups.
- **Access log**: HTTP requests are logged as structured records with `method`, `path`, `status`, `ms`, `ip` and `req_id` (text or JSON, per `LOG_FORMAT`).
- **Events**: the `Type / module` column is labelled `Module`.
- **Device page**: the `Metrics+` tab is removed. Monitoring dashboards cover the same data; the `/devices/{id}/dashboard` API is unchanged.
- **Product page**: the `Reset to ESP presets` button is renamed `Reset to Presets`.
- **Monitoring**: tag-scoped series expand through indexed `device_tags` with hard expansion caps so widgets keep a stable color per series.

### Security
- **MQTT device ACL**: short-topic style devices are limited to their own topics; the ACL is narrower than in 1.11.0.
- **Dev JWT secret**: the platform refuses to start outside setup mode with the public development `JWT_SECRET` default. Set a real secret before upgrading.
- **Event and log scoping**: event and log account filters use each row's own `account_id`.
- **Access log secrets**: the access log records only the URL path. Query strings, including WebSocket `?token=`, are not written, and the firmware download token in `/ota/fw/{token}` is masked as `***`. Earlier builds wrote the full request URI.

### Fixed
- **MQTT TLS client certificates**: `MQTT_TLS_CA` no longer requires client certificates. Previously it turned on mutual TLS on `:8883`, and the setup wizard's **Generate** filled that field, so tokens alone stopped working right after generating certificates. Client certificates are now set with `MQTT_TLS_CLIENT_AUTH`: `none` (default), `request` (verify a certificate if one is presented) or `require` (mutual TLS). An invalid value or `require` without `MQTT_TLS_CA` stops startup.
- **MQTT TLS regeneration**: `POST /api/v1/mqtt/tls/regenerate` (platform admins) reissues the broker certificate at `MQTT_TLS_CERT`/`KEY`/`CA` after setup. The default keeps the CA and existing names; `new_ca: true` creates a new CA. Responses report `restart_required`. The CA key is needed for the default mode, so CAs created before this release must be replaced with `new_ca`. Calls are audited.
- **MQTT TLS certificate names**: the setup wizard's `generate-tls` used only the browser's host name for the certificate CN and SAN, so the broker host devices use (`BROKER_HOST_PUBLIC`) was often missing. The wizard now has a **Certificate host names** field, the certificate covers every listed name plus `localhost` and `127.0.0.1`, and the broker host saved in the wizard is added automatically. The request accepts `hosts` (a list); `host` still works. The CA private key is now saved as `ca-key.pem` (0600) so later certificates can be issued under the same CA.
- **Applet configuration on STM32**: the Save button and autostart toggle are disabled when the firmware's `applet-config` reply has no `config` object. Older firmware used to report a successful save that stored nothing. STM32 config writes are limited to 127 bytes.
- **Mobile layout**: fixed horizontal overflow across narrow viewports (`min-width: 0` on main flex column, responsive wrappers on all Docs, Device Groups, Device Detail and Setup tables, horizontally scrollable `.nav-tabs`, wrapping page headers and plugin rows, 2-up mobile filter selects, symmetric mobile avatar button).
- **Audit log**: an empty filter result was returned as `null`, which crashed the Audit Log page when filtering by `login_blocked`. It now returns `[]`, and the client treats a non-array response as empty.
- **Backend writes**: best-effort database writes log their failures instead of failing silently.
- **Device lookups**: refreshing one device's broker and token mapping no longer rescans every device.
- **Tests**: temporary directory cleanup retries on Windows, where SQLite can keep files locked.
- **Retention**: the hourly cleanup failed on `ingest_dedup` with `no such column: id` on every run, so deduplication rows were never removed. Rows are now deleted by their composite key.
- **Device groups**: product and tag groups showed no member devices.

### Upgrade notes
- MQTT mutual TLS is off unless `MQTT_TLS_CLIENT_AUTH=require` is set. If you relied on `MQTT_TLS_CA` to require client certificates, add that variable on upgrade.
- Set `JWT_SECRET` (or `AUTH_JWT_SECRET`) before starting 1.12.0; the platform will not start with the public development default.
- CoAP is enabled by default: UDP `:5683` and DTLS `:5684` are opened. Restrict them with a firewall, or set `COAP_ENABLED=false`, if the platform should not accept CoAP.
- Migration `009_perf_indexes.sql` runs on startup.
- Migration `010_dtls_psk.sql` adds `devices.dtls_psk`. Existing devices keep the token-derived DTLS key until they are created or rotated with `dtls_psk` enabled.
- If CoAP devices send less often than every 3 minutes, raise `COAP_IDLE_TIMEOUT_SEC` (the old default was 120).

## [1.11.0] - 2026-12-03

### Added
- **MQTT 5 topic aliases**: inbound and outbound topic alias support with `MQTT_TOPIC_ALIAS_MAX` configuration.
- **MCP management tools**: create, update, delete, enable/disable, and rotate tokens for devices; create, update, and delete products; dashboard CRUD and concise RPC output.
- **Per-device log collection**: `logsEnabled` and optional `logLevel` desired attributes synced on update and device reconnect, with controls on the device detail page.
- **Audit Log improvements**: record `login` (password and Google OAuth) and `logout` (`POST /api/v1/auth/logout`) events; filter `/audit-log` by `action` and `entity_type` (`type`) in API and UI; composite DB indexes (`008_audit_log_indexes.sql`).
- **Unified Events & Logs page**: merged device logs into `/events` with kind, device, and unified severity filters, refresh and auto-refresh controls; `/logs` redirects to `/events`.
- **Manual VDS deploy flag**: `deploy_vds` input for `workflow_dispatch` in `.gitea/workflows/build-deb.yml`.

### Fixed
- **Device logs**: always store incoming device logs regardless of `logsEnabled`; normalize unsynced device timestamps; order by insertion ID; surface insert errors; deduplicate only batches with explicit timestamps.
- **Audit Log**: properly scope `Platform.Audit` entries by `account_id`.
- **Monitoring UI**: stabilize legend and stat tile layouts; limit accessible data table under chart widgets to the latest 10 rows.
- **Docs**: remove ESP32-only wording — clarify that any MQTT device following the platform convention is supported.

## [1.10.2] - 2026-11-28

### Fixed
- CI: trigger GitHub release on master sync when a version tag exists and set `GH_REPO` for `gh release`.

## [1.10.1] - 2026-11-26

### Fixed
- Security dependency updates and build fixes for GitHub CI.

## [1.10.0] - 2026-11-20

### Added
- Device tags UI and navigation reorder.
- Prometheus exporter improvements.

### Changed
- Updated Go dependencies and Node 26 toolchain; moved web build back to Vite 7 (Rollup) to drop the AVX2 requirement.
- Pinned `chi` to `v5.5.0`.
