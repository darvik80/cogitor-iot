# Развёртывание на VDS (systemd, без Docker)

Production-развёртывание платформы на виртуальном сервере. Платформа — это **один Go-бинарник**, который systemd запускает как сервис. Никакого Docker, никаких дополнительных процессов.

**Что получается:** `iot.cogitor.dev` — дашборд по HTTPS, MQTT по TCP и WebSocket.

---

## Архитектура

```mermaid
graph TB
    Internet["Internet<br/>(клиенты: браузер, устройства, Node-RED)"]

    subgraph VDS["VPS (Ubuntu / Debian)"]
        direction TB
        NGINX["nginx :80 / :443<br/>TLS termination"]
        SYSTEMD["systemd<br/>cogitor-iot.service"]
        PLAT["/usr/sbin/cogitor-iot<br/>:8080 HTTP (REST + SSE)<br/>:1883 MQTT TCP<br/>:8083 MQTT-over-WS"]
        DB[("SQLite (WAL)<br/>/var/lib/cogitor-iot/")]

        NGINX -->|"proxy_pass :8080"| PLAT
        NGINX -->|"proxy_pass :8083"| PLAT
        SYSTEMD -. "manages" .-> PLAT
        PLAT --> DB
    end

    Internet -->|"https://iot.cogitor.dev<br/>(дашборд + API + SSE)"| NGINX
    Internet -->|"wss://iot.cogitor.dev/mqtt"| NGINX
    Internet -->|"iot.cogitor.dev:1883<br/>(MQTT TCP, напрямую)"| PLAT
```

> **Уточнение к диаграмме**: real-time канал дашборда — WebSocket `/api/v1/ws`, а не SSE. БД может быть SQLite (по умолчанию) или PostgreSQL (`DATABASE_DRIVER=postgres`, `DATABASE_DSN`).

Раскладка одна — [Debian-пакет](#debian-пакет) (`make deb`). `deploy/remote-deploy.sh` и шаги ниже ставят всё в те же каталоги вручную, без учёта dpkg. Раскладка следует FHS (`cogitor-net` ADR-0038, Debian Policy §9.1.1): демон — `/usr/sbin/cogitor-iot`, конфигурация — `/etc/cogitor-iot`, состояние — `/var/lib/cogitor-iot`, логи — `/var/log/cogitor-iot`. `preinst` отказывается обновлять хост, где ещё остались данные в старых раскладках (дерево `/opt/cogitor-iot/{lib,etc}` до 2.0 или промежуточные `/var/opt/cogitor-iot` и `/opt/cogitor-iot/var`), и печатает рецепт миграции; пути перечислены в [Debian-пакет](#debian-пакет).

## CI/CD pipeline

```mermaid
graph TB
    DEV["Merge request<br/>(ветка разработки)"] --> CI["ci.yml<br/>(vet, go test, lint + тесты + build дашборда, сборка .deb)"]
    CI -->|"зелёный"| MR["merge в master<br/>(сборка, деплоя нет)"]
    MR --> TAG["тег vX.Y.Z<br/>(version.txt = тег)"]

    %% tag → артефакты
    TAG --> REL["release.yml<br/>(одна сборка на релиз)"]
    REL -->|"generic package"| PKG["cogitor-products<br/>(слоты latest и X.Y.Z)"]
    REL -->|"buildx + push"| HUB["Docker Hub<br/>(X.Y.Z, latest)"]
    REL --> GREL["Gitea Release<br/>(.deb как asset)"]

    %% артефакты → хосты (только вручную)
    PKG --> DEP["deploy.yml<br/>(только workflow_dispatch + confirm)"]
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

## Пререквизиты

| Компонент | Требование |
|-----------|-----------|
| VPS | Linux (Ubuntu 22+, Debian 12+), 512 МБ RAM, 1 vCPU |
| DNS | Запись `iot.cogitor.dev` → IP сервера |
| SSH | Пользователь с `sudo NOPASSWD` |
| nginx | Для TLS-терминации HTTPS и WSS |
| Домен | Для Let's Encrypt (или self-signed для internal use) |

---

## Подготовка сервера

### 1. Пользователь и каталоги

Пакет создаёт их в `postinst` (при ручной установке повторите те же шаги). У сервисного пользователя нет домашнего каталога. Бинарник и юнит остаются во владении root; сервису принадлежат `/etc/cogitor-iot` (мастер настройки пишет туда `config.yml` и сертификаты), `/var/lib/cogitor-iot` и `/var/log/cogitor-iot`.

```bash
# На сервере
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
# Файловый лог в /var/log/cogitor-iot, ротация через /etc/logrotate.d/cogitor-iot.
StandardOutput=append:/var/log/cogitor-iot/cogitor-iot.log
StandardError=append:/var/log/cogitor-iot/cogitor-iot.log
SyslogIdentifier=cogitor-iot

# Состояние, логи и конфиг мастера живут в своих FHS-деревьях (cogitor-net
# ADR-0038). systemd создаёт каталоги, назначает владельца и держит их
# записываемыми при ProtectSystem=strict, поэтому ReadWritePaths= не нужен.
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

### 3. Переменные окружения

Сам бинарник `.env` не читает; здесь файл загружает systemd через `EnvironmentFile=` в юните выше. Заданные здесь значения — это OS env, поэтому они перекрывают любой `config.yml`.

```bash
sudo tee /etc/cogitor-iot/.env << 'EOF'
# --- Обязательные ---
PUBLIC_BASE_URL=https://iot.cogitor.dev
JWT_SECRET=<сгенерировать-случайный-64-символа>
# MQTT TCP/TLS-хост для устройств (за Cloudflare — отдельное DNS-only имя, см. «Cloudflare» ниже)
BROKER_HOST_PUBLIC=iot.cogitor.dev
# MQTT over WebSocket идёт через nginx (location /mqtt ниже)
MQTT_WS_PUBLIC_URL=wss://iot.cogitor.dev/mqtt

# --- База данных (SQLite по умолчанию; или DATABASE_DRIVER=postgres + DSN postgres://) ---
DATABASE_DRIVER=sqlite
DATABASE_DSN=/var/lib/cogitor-iot/platform.db

# --- Сеть ---
HTTP_ADDR=:8080
MQTT_ADDR=:1883

# --- Опционально ---
TIMEZONE=UTC
TELEMETRY_RETENTION_DAYS=30
LOG_LEVEL=info
EOF

sudo chown root:cogitor-iot /etc/cogitor-iot/.env
sudo chmod 640 /etc/cogitor-iot/.env
```

### 4. Первый запуск — мастер настройки

Администратора в env нет (переменные `ADMIN_*` игнорируются). При первом запуске БД пуста, поэтому платформа вместо дашборда поднимает на `:8080` **мастер настройки** (`/setup`, API `/api/v1/setup/*`). Он создаёт администратора и аккаунт по умолчанию — см. [Эксплуатация → мастер настройки](11-operations.md#первый-запуск-мастер-настройки).

- Эндпоинты мастера без авторизации — откройте мастер **до** включения публичного сайта в nginx, например через `ssh -L 8080:127.0.0.1:8080 user@HOST` и `http://localhost:8080/setup`.
- На шаге 1 DSN по умолчанию — `/var/lib/cogitor-iot/platform.db`, тот же путь, на который указывает `DATABASE_DSN` в `.env`; `/var/lib/cogitor-iot` доступен на запись при `ProtectSystem=strict`.
- Мастер сохраняет результат (включая каталог сертификатов MQTT) в `/etc/cogitor-iot/config.yml`; `/etc/cogitor-iot` доступен на запись и переживает обновления.
- После завершения мастера перезапустите сервис, чтобы маршруты мастера отключились.

---

## nginx (TLS-терминация)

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

    # Дашборд + API (WebSocket upgrades для /api/v1/ws)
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

**Порты на firewall:**

| Порт | Протокол | Назначение |
|------|----------|-----------|
| 80 | TCP | HTTP → redirect на HTTPS |
| 443 | TCP | HTTPS (дашборд + API + WebSocket + MQTT-over-WebSocket) |
| 1883 | TCP | MQTT TCP (для устройств) |
| 8883 | TCP | MQTT over TLS (только если заданы `MQTT_TLS_CERT` / `MQTT_TLS_KEY`) |

---

## Cloudflare

Прокси Cloudflare (оранжевое облако) пропускает только HTTP(S) и WebSocket на стандартных портах. HTTPS, WebSocket дашборда и MQTT over WebSocket (`wss://…/mqtt` через nginx) через него работают, а MQTT по TCP (1883) и TLS (8883) — нет. Опубликуйте MQTT под отдельным именем с режимом **DNS only** (серое облако), указывающим на IP сервера:

| DNS-запись | Прокси | Для чего |
|---|---|---|
| `iot.cogitor.dev` → IP сервера | proxied | дашборд, API, `wss://iot.cogitor.dev/mqtt` |
| `iot-mqtt.cogitor.dev` → IP сервера | DNS only | `mqtt://iot-mqtt.cogitor.dev:1883`, `mqtts://iot-mqtt.cogitor.dev:8883` |

```bash
# /etc/cogitor-iot/.env
PUBLIC_BASE_URL=https://iot.cogitor.dev
BROKER_HOST_PUBLIC=iot-mqtt.cogitor.dev
MQTT_WS_PUBLIC_URL=wss://iot.cogitor.dev/mqtt
```

В `config.yml` (шаг 7 мастера пишет то же самое): `platform.broker_host_public` и `mqtt.ws_public_url`. После изменения перезапустите сервис — credentials устройств, Settings, статус MQTT и эндпоинт внешних плагинов покажут новый хост. Устройства, уже прошитые со старым хостом, нужно перепровизионить.

- DNS-only имя раскрывает IP сервера; для «сырого» MQTT это неизбежно (если не брать Cloudflare Spectrum).
- Для `mqtts://` сертификат брокера должен быть выпущен на `iot-mqtt.cogitor.dev` (например, `sudo certbot certonly --nginx -d iot-mqtt.cogitor.dev` или DNS-challenge; файлы сертификатов в `/etc/cogitor-iot/certs/mqtt/` должны быть доступны на чтение пользователю `cogitor-iot`), а не Cloudflare Origin Certificate — устройства ему не доверяют. См. [05-mqtt-tls.md](05-mqtt-tls.md).
- В режиме SSL **Full (strict)** nginx всё равно нужен валидный сертификат для `iot.cogitor.dev` (Let's Encrypt или Cloudflare Origin Certificate).

---

## Деплой бинарника

### Из CI (ручной запуск)

Ничего не ставится на этот хост само: **`.gitea/workflows/deploy.yml`** запускается только вручную, с `target=vds` и полем `confirm`, в котором нужно повторить деплой-хост. Пакет он не собирает — скачивает `.deb`, который опубликовал `release.yml` для этой версии, и ставит его:

1. Находит `cogitor-iot_<version>_amd64.deb` в слоте реестра `cogitor-products`
2. Читает поля пакета (`dpkg-deb -f`: Package, Version, Architecture) до того, как трогать хост
3. `scp` на сервер, `sudo dpkg -i`, `apt-get install -f`
4. Ждёт, пока `systemctl is-active cogitor-iot` и `http://127.0.0.1:8080/healthz` не пройдут вместе

Ручная сборка (`make build-linux` + `deploy/remote-deploy.sh`, см. [Ручной деплой](#ручной-деплой)) кладёт бинарник в те же каталоги, но без учёта dpkg; на одном хосте выбирайте что-то одно.

**Секреты Gitea:**

| Секрет | Значение |
|--------|---------|
| `COGITOR_DEPLOY_HOST` | SSH-хост, на который ставится `.deb`, — он же строка, которую должен повторять `confirm`. Если перед дашбордом стоит CDN, это имя источника, а не проксируемый домен: `iot.cogitor.dev` отвечает с Cloudflare, где SSH нет |
| `COGITOR_DEPLOY_USER` | SSH-пользователь с sudo NOPASSWD |
| `COGITOR_DEPLOY_SSH_KEY` | Приватный ключ ed25519 (публичный в `authorized_keys`) |
| `DEB_GITEA_TOKEN` | Доступ к пакету в реестре `cogitor-products` |

### Ручной деплой

```bash
# Локально — собрать и загрузить
make build-linux
scp bin/cogitor-iot darvik@HOST:/tmp/cogitor-iot.new

# На сервере — установить и перезапустить (бинарник в /usr/sbin остаётся во владении root)
ssh darvik@HOST '
  sudo install -o root -g root -m 755 /tmp/cogitor-iot.new /usr/sbin/cogitor-iot
  sudo systemctl restart cogitor-iot
  sleep 2
  systemctl is-active --quiet cogitor-iot && echo "OK" || echo "FAILED"
'
```

---

## Проверка

```bash
# Статус сервиса
sudo systemctl status cogitor-iot

# Логи
sudo tail -f /var/log/cogitor-iot/cogitor-iot.log
sudo journalctl -u cogitor-iot -f

# Health endpoints
curl -fsS https://iot.cogitor.dev/healthz   # liveness
curl -fsS https://iot.cogitor.dev/readyz    # readiness (MQTT + DB)

# MQTT — подписка с кредами устройства на его собственные downlink-топики
# (маска '#' отклоняется ACL брокера)
mosquitto_sub -h iot.cogitor.dev -u 'product.device' -P '<token>' -v -t 'v1/me/r/req'
# отправить тестовую телеметрию
mosquitto_pub -h iot.cogitor.dev -u 'product.device' -P '<token>' -t 'v1/t' -m '{"temp":21.5}'
```

---

## Обновление платформы

Релизный тег (`vX.Y.Z`) собирает и публикует `.deb`; хост обновляется только когда вручную запускается `.gitea/workflows/deploy.yml` с `target=vds` и этой версией:
1. Скачивает опубликованный `.deb`
2. Ставит его через `dpkg -i` (перезапуск сервиса ~2 секунды простоя)
3. Проверяет, что юнит активен и отвечает на `/healthz`

SQLite-база и данные лежат в `/var/lib/cogitor-iot/` — не затрагиваются при обновлении. При PostgreSQL данные хранятся на сервере БД; бэкап через `pg_dump` (см. [Эксплуатация → База данных](11-operations.md#база-данных)).

---

## Debian-пакет

Поддерживаемая установка: собрать `.deb` через `make deb` (запускает `deb/build.sh`, нужен Linux или WSL с `dpkg-deb`, Node и Go). Тот же пакет собирает `ci.yml` при каждом merge request и push, `release.yml` публикует его в реестр `cogitor-products` и прикладывает к Gitea Release на теге `v*`, а `deploy.yml` ставит опубликованную версию на VPS.

```bash
make deb                                   # → dist/cogitor-iot_<version>_amd64.deb (версия из version.txt)
sudo apt install ./dist/cogitor-iot_<version>_amd64.deb
```

| Что | Где |
|-----|-----|
| Бинарник | `/usr/sbin/cogitor-iot` (во владении root, не изменяется сервисом) |
| Системный пользователь / группа | `cogitor-iot` (создаётся в `postinst`, home `/nonexistent`, без login shell; удаляется при `purge`) |
| Конфиг | `/etc/cogitor-iot/config.yml` (записывается мастером настройки), сертификаты в `/etc/cogitor-iot/certs/`; пример в `/etc/cogitor-iot/config.yml.example`, необязательный операторский `/etc/cogitor-iot/.env` |
| Данные | `/var/lib/cogitor-iot` (файл SQLite по умолчанию `/var/lib/cogitor-iot/platform.db`, прошивки в `/var/lib/cogitor-iot/firmware`) |
| Логи | `/var/log/cogitor-iot/cogitor-iot.log` (ротация через `/etc/logrotate.d/cogitor-iot`) |
| systemd-юнит | `/usr/lib/systemd/system/cogitor-iot.service` (исходник: `deb/cogitor-iot.service`) |
| tmpfiles | `/usr/lib/tmpfiles.d/cogitor-iot.conf` (пересоздаёт каталог и файл лога при загрузке) |

Юнит запускается от `cogitor-iot` с `WorkingDirectory=/var/lib/cogitor-iot`, необязательным `EnvironmentFile=/etc/cogitor-iot/.env`, `ProtectSystem=strict` и `UMask=0027`; `StateDirectory=`/`LogsDirectory=`/`ConfigurationDirectory=` создают три каталога с нужным владельцем и держат их записываемыми при `ProtectSystem=strict` (поэтому `ReadWritePaths=` нет). `postinst` создаёт пользователя и каталоги, включает и (пере)запускает сервис и печатает адрес мастера `http://<host>:8080`. Мастер сохраняет результат в `/etc/cogitor-iot/config.yml`; при обновлении файл сохраняется. `purge` удаляет файлы пакета, юнит, tmpfiles и пользователя, но оставляет `/var/lib/cogitor-iot`, `/etc/cogitor-iot` и `/var/log/cogitor-iot` и печатает команду для их удаления. Хост на старой раскладке (до 2.0 — `/opt/cogitor-iot/{lib,etc}`, либо промежуточные `/var/opt/cogitor-iot` / `/opt/cogitor-iot/var`) `preinst` отклоняет с шагами миграции. Предупреждения безопасности мастера действуют и здесь — завершите его до открытия порта 8080 наружу.

---

## Сводка эндпоинтов

| Сервис | URL |
|--------|-----|
| Дашборд / API | `https://iot.cogitor.dev` |
| WebSocket (real-time) | `wss://iot.cogitor.dev/api/v1/ws` |
| MQTT TCP | `iot.cogitor.dev:1883` |
| MQTT TLS (опционально) | `mqtts://iot.cogitor.dev:8883` |
| MQTT WebSocket | `wss://iot.cogitor.dev/mqtt` |
| Healthcheck | `https://iot.cogitor.dev/healthz` |

Docker / Synology: [13-deploy-docker.md](13-deploy-docker.md).
