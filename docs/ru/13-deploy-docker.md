# Деплой в Docker (Synology / compose)

Контейнерный деплой платформы — удобно для NAS (Synology, QNAP) или любого Docker-хоста. Многоэтапная сборка: Node.js → Go → Alpine (итоговый образ ~30 МБ).

Способы запустить один и тот же образ:

- **Docker Hub** — готовый multi-arch образ `darvik80/cogitor-iot`, на хосте не нужны ни репозиторий, ни инструменты сборки (см. [Из Docker Hub](#из-docker-hub));
- **Docker Compose** — корневой `docker-compose.yml` (сервис `platform`, опционально `nodered`), порты и папки хоста в `.env`;
- **`docker run`** — на любом хосте, локальная сборка;
- **Gitea CI** — `.gitea/workflows/deploy.yml` с `target=docker` пересобирает образ и пересоздаёт контейнер на раннере Synology; запускается только вручную и с подтверждением.

Продакшн на VPS работает через systemd — см. [12-deploy-vds.md](12-deploy-vds.md).

---

## Устройство образа

```
docker build -t localhost/cogitor-iot:latest .
         │
         ├── node:26-bookworm     → npm ci && npm run build  (React SPA)
         ├── golang:1.27-bookworm → go build                 (Go-бинарник + встроенный SPA)
         └── alpine:3.24          → /opt/cogitor-iot/bin/cogitor-iot
                                    │
                              ┌─────┴──────┐
                              │  Контейнер │   пользователь "platform" (uid 1000)
                              │  :8080 HTTP│   через docker-entrypoint.sh (su-exec)
                              │  :1883 MQTT│
                              │  :8083 WS  │
                              │  :8883 TLS │
                              └─────┬──────┘
                                    │
                 <папка хоста>/
                 ├── data/ → /var/opt/cogitor-iot/lib   SQLite platform.db + firmware/
                 └── etc/  → /var/opt/cogitor-iot/etc   config.yml (мастер установки) + certs/
```

Что зашито в образ (`Dockerfile`, `docker-entrypoint.sh`):

| | Значение |
|---|---|
| Порты контейнера | `8080` HTTP, `1883` MQTT, `8083` MQTT over WebSocket, `8883` MQTT over TLS (`EXPOSE`) |
| Env слушателей | `HTTP_ADDR=:8080`, `MQTT_ADDR=:1883`, `MQTT_WS_ADDR=:8083`, `MQTT_TLS_ADDR=:8883` |
| База | `SQLITE_PATH=/var/opt/cogitor-iot/lib/platform.db` (DSN по умолчанию; мастер установки подставляет тот же путь) |
| Тома | `/var/opt/cogitor-iot/lib`, `/var/opt/cogitor-iot/etc` (`VOLUME`) |
| Здоровье | `HEALTHCHECK` → `GET /healthz` (отвечает и в режиме мастера установки) |
| Entrypoint | от root: `chown` каталогов `lib/` и `etc/` на uid 1000, затем `su-exec platform`; при `--user` запускает команду как есть, права на тома — ваша забота |

**Порты:** меняйте только **хостовую** сторону (`-p ХОСТ:КОНТЕЙНЕР`). Порты контейнера зафиксированы образом. Если порт хоста отличается от порта контейнера, сообщите платформе, какой порт использовать клиентам: `PUBLIC_BASE_URL` для HTTP и `MQTT_PUBLIC_PORT` / `MQTT_WS_PUBLIC_PORT` / `MQTT_TLS_PUBLIC_PORT` для MQTT (они показываются в credentials устройств, в Settings и в статусе MQTT). Compose и CI-воркфлоу выставляют MQTT-порты автоматически.

**Папки:** оба bind-монтирования могут принадлежать root на хосте — entrypoint при каждом старте отдаёт их uid 1000. `config.yml` содержит секреты и пишется с правами `0600`.

---

## Из Docker Hub

Образ публикует `.gitea/workflows/release.yml` (см. [Публикация в Docker Hub](#публикация-в-docker-hub)):

| Тег | Содержимое |
|---|---|
| `darvik80/cogitor-iot:latest` | последний релизный тег (теги вида `2.1.0-rc1` его не сдвигают) |
| `darvik80/cogitor-iot:X.Y.Z` | релиз `vX.Y.Z` — в продакшене закрепляйте его |

Платформы: `linux/amd64`, `linux/arm64` (Docker сам выберет нужную; Synology на ARM и 64-битный Raspberry Pi работают как есть).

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

Откройте `http://<host>:8080/setup` и пройдите [мастер установки](#первый-запуск--мастер-установки). Если порты хоста другие, добавьте `-e MQTT_PUBLIC_PORT=…` (и `MQTT_WS_PUBLIC_PORT` / `MQTT_TLS_PUBLIC_PORT`), как в разделе [docker run](#docker-run-1).

### Docker Compose без репозитория

Скопируйте на хост корневой [`docker-compose.yml`](../../docker-compose.yml) (нужен только сервис `platform`) или используйте минимальный файл:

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

1. **Реестр** → найдите `darvik80/cogitor-iot` → **Загрузить**, тег `latest` (или версию).
2. В File Station создайте `docker/cogitor-iot/data` и `docker/cogitor-iot/etc`.
3. **Образ** → выберите его → **Запустить**:
   - имя контейнера `cogitor-iot`, включите **автоперезапуск**;
   - **Порты**: локальный `9083` → контейнер `8080`, `1883` → `1883`, `8083` → `8083`, `8883` → `8883` (TCP);
   - **Тома**: `docker/cogitor-iot/data` → `/var/opt/cogitor-iot/lib`, `docker/cogitor-iot/etc` → `/var/opt/cogitor-iot/etc`;
   - **Переменные среды**: `MQTT_PUBLIC_PORT`, `MQTT_WS_PUBLIC_PORT`, `MQTT_TLS_PUBLIC_PORT` = выбранные выше локальные порты (нужны, только если они отличаются от портов контейнера).
4. Откройте `http://<nas-ip>:9083/setup`.

### Обновление развёртывания из Docker Hub

Данные и `config.yml` лежат в папках хоста, поэтому контейнер можно пересоздавать в любой момент:

```bash
docker pull darvik80/cogitor-iot:latest
docker rm -f cogitor-iot
docker run …                         # та же команда, что выше
# compose: docker compose pull && docker compose up -d
```

В Container Manager: **Реестр** → загрузите тег заново, затем остановите контейнер и пересоздайте его из нового образа с теми же настройками (**Действие → Сбросить** в DSM 7.2+, иначе удалите и запустите заново).

Для отката запустите предыдущий тег `X.Y.Z` с теми же папками. Миграции базы применяются при старте и не откатываются — перед обновлением между версиями сохраните `data/platform.db` и `etc/config.yml`.

---

## Docker Compose

Из корня репозитория:

```bash
cp .env.example .env                   # порты, папки хоста, имя образа
cp platform.env.example platform.env   # опционально: закреплённые настройки платформы
docker compose up -d                   # готовый образ с Docker Hub
docker compose up -d --build           # или: сборка из текущего checkout
docker compose --profile nodered up -d # + Node-RED
```

Без `.env` действуют значения по умолчанию из таблицы ниже, так что просто `docker compose up -d` тоже работает. На хосте без репозитория достаточно одного `docker-compose.yml` (плюс необязательные `.env` / `platform.env`): если локального образа нет, Compose скачает `COGITOR_IMAGE`.

`.env` используется только для подстановки `${…}` — в контейнер из него ничего не попадает. В корневом `.env.example` есть и переменные bare-metal запуска (`HTTP_ADDR`, `DATABASE_DSN=./data/…`, …); Compose их игнорирует.

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `COGITOR_IMAGE` | `darvik80/cogitor-iot:latest` | Запускаемый образ (amd64 + arm64); `--build` помечает локальную сборку этим именем |
| `COGITOR_VERSION` | `dev` | Build arg `VERSION` для `--build` |
| `COGITOR_CONTAINER_NAME` | `cogitor-iot` | Имя контейнера |
| `COGITOR_HTTP_PORT` | `8080` | Порт хоста → 8080 |
| `COGITOR_MQTT_PORT` | `1883` | Порт хоста → 1883, он же `MQTT_PUBLIC_PORT` |
| `COGITOR_MQTT_WS_PORT` | `8083` | Порт хоста → 8083, он же `MQTT_WS_PUBLIC_PORT` |
| `COGITOR_MQTT_TLS_PORT` | `8883` | Порт хоста → 8883, он же `MQTT_TLS_PUBLIC_PORT` |
| `COGITOR_DATA_DIR` | `./cogitor/data` | Папка хоста → `/var/opt/cogitor-iot/lib` |
| `COGITOR_ETC_DIR` | `./cogitor/etc` | Папка хоста → `/var/opt/cogitor-iot/etc` |
| `NODERED_PORT` | `1880` | Порт Node-RED на хосте (профиль `nodered`) |

Изменения в `.env` применяются при следующем `docker compose up -d` (Compose пересоздаёт контейнер, если поменялись порты, тома или окружение).

`platform.env` передаётся через `env_file` и необязателен. Каждая переменная из него **перекрывает** `config.yml` мастера установки, поэтому оставляйте только то, что хотите закрепить (`PUBLIC_BASE_URL`, `BROKER_HOST_PUBLIC`, `JWT_SECRET`, `DATABASE_*`, `MQTT_TLS_*`, …), и не оставляйте переменные с пустым значением: пустая переменная всё равно считается заданной и скрывает значение из `config.yml`.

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

Другие порты хоста, например HTTP на 9083 и MQTT на 11883:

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

Бинарник не читает `.env`; используйте `-e VAR=…` или `--env-file <файл>`.

- Мастер установки (первый запуск): `http://<host>:<HTTP-порт>/setup`
- MQTT: `mqtt://<host>:<MQTT-порт>`, WS: `ws://<host>:<WS-порт>/`, TLS: `mqtts://<host>:<TLS-порт>` (только если заданы cert/key)

---

## Конфигурация

Приоритет: **OS env → `./config.yml` (= `/opt/cogitor-iot/config.yml`, не на томе) → `/var/opt/cogitor-iot/etc/config.yml`**. Полный список переменных — [11-operations.md](11-operations.md#конфигурация).

### Первый запуск — мастер установки

При пустой базе контейнер отдаёт **мастер установки** на HTTP-порту (`/setup`, API `/api/v1/setup/*`) — логина администратора по умолчанию нет, переменные `ADMIN_*` игнорируются. Подробнее: [Эксплуатация → мастер установки](11-operations.md).

- На шаге 1 оставьте предложенный SQLite DSN (`/var/opt/cogitor-iot/lib/platform.db`) — он лежит на томе данных.
- Мастер пишет `config.yml` в `/var/opt/cogitor-iot/etc/config.yml` (том etc) и продолжает запуск платформы; следующий старт контейнера прочитает его оттуда.
- На шаге 7 укажите публичный URL и хост брокера **со стороны хоста** (например, `http://192.168.1.22:9083`, `192.168.1.22`).
- Эндпоинты мастера не требуют авторизации: проходите его из доверенной сети.

### MQTT TLS

Положите файлы в `<папка etc на хосте>/certs/mqtt/` (или сгенерируйте мастером в `/var/opt/cogitor-iot/etc/certs/mqtt`) и задайте `MQTT_TLS_CERT` / `MQTT_TLS_KEY` (пути внутри контейнера: `/var/opt/cogitor-iot/etc/certs/mqtt/…`). См. [05-mqtt-tls.md](05-mqtt-tls.md).

---

## Synology NAS + Gitea CI

`.gitea/workflows/deploy.yml` с `target=docker` запускается **только вручную** (**workflow_dispatch**) — push в `master` теперь собирает и тестирует, но контейнер не трогает. Первый шаг отказывается продолжать, если в поле `confirm` не повторено имя контейнера, так что случайная кнопка «Run workflow» до хоста не дойдёт. Дальше — один джоб на раннере NAS (образ собирается там же, где работает контейнер):

1. Печатает итоговые настройки (удобно проверить, что переменные подхватились).
2. Собирает `localhost/<контейнер>:latest` и `localhost/<контейнер>:<версия>` с `--pull`, `VERSION` (из `version.txt`), `COMMIT` (короткий SHA) и `BUILDPLATFORM`, равным архитектуре самого хоста — здесь стадии тулчейна не должны наследовать значение по умолчанию из Dockerfile.
3. Пересоздаёт контейнер с `--restart unless-stopped`, публикует все пять портов и монтирует `<COGITOR_HOST_DIR>/data` → `/var/opt/cogitor-iot/lib`, `<COGITOR_HOST_DIR>/etc` → `/var/opt/cogitor-iot/etc`. Отсутствующие папки Docker создаёт сам.
4. Ждёт, пока healthcheck контейнера станет `healthy` (до 2 мин, на `unhealthy` прекращает ждать сразу), перепроверяет через 30 с; иначе печатает последние 100 строк лога и падает.
5. Удаляет «висячие» образы.

Запуски идут строго по одному на цель (`concurrency`), поэтому два быстрых запуска не столкнутся на `docker rm` / `docker run`. Джоб использует `runs-on: ubuntu-latest` — эта метка должна вести на раннер на самом Docker-хосте.

Почему образ собирается здесь, а не тянется с Hub: это самый частый деплой, и сборка из проверенного ref не зависит от доступности Docker Hub. `release.yml` публикует тот же `Dockerfile` для остальных хостов.

**Требование к раннеру.** Новые версии Gitea runner дают контейнерным джобам не сокет демона, а Docker-*прокси* и после окончания джоба удаляют всё, что через него создано. Джоб при этом зелёный, но в конце лога видно `removing container cogitor-iot the job left behind`, и контейнера нет (образ остаётся). Смонтируйте настоящий сокет в `config.yaml` раннера и перезапустите раннер:

```yaml
container:
  options: -v /var/run/docker.sock:/var/run/docker.sock
  valid_volumes:
    - /var/run/docker.sock
```

Это действует на все джобы этого раннера: запущенные ими контейнеры больше не удаляются автоматически, как в старых версиях раннера.

Всё переопределяется **переменными репозитория** (Settings → Actions → Variables), править файл не нужно. Переменные читаются в момент старта запуска: после изменения перезапустите воркфлоу (**Run workflow** / workflow_dispatch), чтобы применить. При смене `COGITOR_CONTAINER_NAME` удалите старый контейнер вручную (`docker rm -f <старое имя>`), иначе он держит порты хоста и новый не стартует.

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `COGITOR_CONTAINER_NAME` | `cogitor-iot` | Имя контейнера и образа |
| `COGITOR_HTTP_PORT` | `9083` | Порт хоста → 8080 |
| `COGITOR_METRICS_PORT` | `9102` | Порт хоста → 9102 (`/metrics`) |
| `COGITOR_MQTT_PORT` | `1883` | Порт хоста → 1883 (+ `MQTT_PUBLIC_PORT`) |
| `COGITOR_MQTT_WS_PORT` | `8083` | Порт хоста → 8083 (+ `MQTT_WS_PUBLIC_PORT`) |
| `COGITOR_MQTT_TLS_PORT` | `8883` | Порт хоста → 8883 (+ `MQTT_TLS_PUBLIC_PORT`) |
| `COGITOR_HOST_DIR` | `/volume1/docker/cogitor-iot` | Содержит `data/` и `etc/` |
| `PUBLIC_BASE_URL`, `BROKER_HOST_PUBLIC`, `MQTT_WS_PUBLIC_URL`, `TIMEZONE` | — | Передаются как `-e` только если заданы; иначе действует `config.yml` |
| `DOCKER_API_VERSION` | `1.43` | Версия API Docker-клиента (демон Synology не принимает более новые) |

Дашборд: `http://<nas-ip>:9083` · MQTT: `<nas-ip>:1883`.

### Публикация в Docker Hub

Развёртывание опубликованного образа: [Из Docker Hub](#из-docker-hub).

`release.yml` собирает тот же `Dockerfile` через buildx + QEMU на раннере `devops.local`. Стадии Node и Go закреплены за `--platform=$BUILDPLATFORM`, поэтому бандл и бинарник собираются один раз на архитектуре самого билдера, а QEMU остаётся только для сборки финального Alpine-слоя под каждую цель. Версия берётся из тега, и `version.txt` обязан ей соответствовать — иначе запуск останавливается до сборки, и образ с пакетом не могут разойтись.

| Событие | Публикуемые теги |
|---|---|
| push тега `vX.Y.Z` | `X.Y.Z`, плюс `latest`, если в теге нет префикса релиза (`-rc1` и т.п.) |
| workflow_dispatch на любой ветке | никаких — только сборка |

Push в `master` не публикует ничего: раньше `latest` сдвигался вместе с ним, и хосты могли стянуть сборку, оказавшуюся нерабочей.

Секреты: `DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN` (access token Docker Hub). Переменные: `DOCKERHUB_IMAGE` (по умолчанию `darvik80/cogitor-iot`), `DOCKER_PLATFORMS` (по умолчанию `linux/amd64,linux/arm64`; для arm64 раннеру нужен привилегированный QEMU/binfmt — если его нет, задайте `linux/amd64`). Репозиторий Hub под новым именем ещё не создан (старые образы лежат в `darvik80/iot-platform`); первый релизный тег создаст его при push.

### Ручная пересборка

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

## Обновление

Данные лежат в папках хоста, поэтому пересоздание контейнера безопасно:

```bash
docker compose pull && docker compose up -d      # compose, образ с Docker Hub
docker compose up -d --build                     # compose, локальная сборка
# или: docker build … && docker rm -f cogitor-iot && docker run … (те же аргументы)
```

Перед крупными обновлениями сделайте копию `data/platform.db` (остановите контейнер или выполните на хосте `sqlite3 platform.db ".backup out.db"` — в образе `sqlite3` нет) и `etc/config.yml`.

---

## Проверка

```bash
docker ps --filter name=cogitor-iot          # в STATUS видно (healthy)
docker logs -f cogitor-iot
curl -fsS http://localhost:<HTTP-порт>/healthz
curl -fsS http://localhost:<HTTP-порт>/readyz     # 503, пока не поднят MQTT; "setup" в режиме мастера
docker exec cogitor-iot ls -l /var/opt/cogitor-iot/lib /var/opt/cogitor-iot/etc
```

---

## Конфликт порта 1883

Если на хосте 1883 занят другим брокером, опубликуйте MQTT на другом порту: `COGITOR_MQTT_PORT=1884` (compose / переменная Gitea) или `-p 1884:1883 -e MQTT_PUBLIC_PORT=1884` (`docker run`). Устройства подключаются к `mqtt://<host>:1884`, и именно этот порт платформа показывает в credentials устройств.

---

## Node-RED (опционально)

Сервис `nodered` в `docker-compose.yml`, запускается с `--profile nodered`:

- образ `nodered/node-red:4.0`, контейнер `cogitor-nodered`, порт `${NODERED_PORT:-1880}:1880`
- `extra_hosts: host.docker.internal:host-gateway`
- env `NODERED_CREDENTIAL_SECRET` (по умолчанию `cogitor-nodered-dev`), `MQTT_BROKER_HOST` (по умолчанию `platform` — сервис из compose; для платформы вне compose — `host.docker.internal`, для Podman `host.containers.internal`, либо LAN IP), `ACCOUNT_SLUG`
- bind-монтирования `./deploy/nodered/data:/data`, `./deploy/nodered/settings.js`, `./deploy/nodered/flows.json`, `./deploy/nodered/entrypoint.sh`

`MQTT_BROKER_HOST` подставляется в `deploy/nodered/data/flows.json` только при первом старте; чтобы поменять позже, отредактируйте broker-ноду в Node-RED или удалите этот файл. Шаблон флоу подключается к порту 1883 хоста `MQTT_BROKER_HOST`; при `MQTT_BROKER_HOST=platform` это порт контейнера, независимо от `COGITOR_MQTT_PORT`. Отдельных MQTT-учёток у Node-RED нет — зарегистрируйте его как **внешний плагин** в дашборде и используйте выданные `extplg_…` логин/пароль. Настройка автоматизаций — [06-automation.md](06-automation.md).

---

## Сводка портов

| Порт хоста (по умолчанию) | Порт контейнера | Протокол | Назначение |
|---|---|---|---|
| `COGITOR_HTTP_PORT` (8080 compose / 9083 CI) | 8080 | HTTP | Дашборд + API (+ мастер установки при первом запуске) |
| `COGITOR_MQTT_PORT` (1883) | 1883 | MQTT TCP | Устройства |
| `COGITOR_MQTT_WS_PORT` (8083) | 8083 | MQTT WS | Устройства (WebSocket) |
| `COGITOR_MQTT_TLS_PORT` (8883) | 8883 | MQTT TLS | Устройства (TLS; слушатель только при заданных cert/key) |
| `NODERED_PORT` (1880) | 1880 | HTTP | Node-RED (опционально) |

VPS (systemd): [12-deploy-vds.md](12-deploy-vds.md).
