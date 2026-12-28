# Discovery для внешних плагинов

[English version](../en/20-external-plugin-discovery.md)

Внешний плагин уже слышит все события своего аккаунта на шине правил и умеет адресовать команды устройству — но только если заранее знает имена продукта, устройства и RPC-методов. Эта страница описывает контракт интеграции, который позволяет спрашивать: запросы `platform.*` по той же MQTT-шине правил дают плагину перечислить свои устройства и продукты, прочитать полные reported- и desired-атрибуты, получить объявленный и живой каталог RPC-методов и вызвать RPC — без второго пароля, API-токена и изменений ACL. Контракт реализован в `internal/services/discovery.go`, `internal/mqtt/discovery.go` и `internal/protocol/topics.go`; устройство топиков и форматы событий самой шины — в [06-automation.md](06-automation.md), регистрация плагина — в [08-external-plugins.md](08-external-plugins.md).

## 1. Коротко

| Параметр | Значение |
|---|---|
| Топик запроса | `{prefix}/commands/{account_slug}/_platform/{plugin_id}/discovery` |
| Топик ответа | `{prefix}/events/{account_slug}/_platform/{plugin_id}/discovery/reply` |
| `{prefix}` | `RULES_BUS_PREFIX`, по умолчанию `platform/v1` |
| Транспорт | MQTT, шина правил включена (`RULES_BUS_ENABLED`, по умолчанию `true`) |
| Учётные данные | собственные `mqtt_user` / `mqtt_pass` плагина из регистрации |
| QoS ответа | 1 (без retain) |
| Конверт | один JSON-объект на публикацию, один ответ на запрос, сопоставление по `id` |
| Пагинация | курсорная, `limit` по умолчанию 50, максимум 200 |
| Бюджет ответа | списки подрезаются до 64 КиБ; ответ по одному устройству не подрезается |
| Ограничение частоты | 10 запросов/с на плагин, всплеск 20 |
| Версия контракта | `1` (возвращает `platform.hello`) |

`_platform` — зарезервированный псевдо-продукт: настоящие идентификаторы продуктов и устройств соответствуют `[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}`, поэтому ведущее подчёркивание с ними никогда не пересечётся. Вместо собственного идентификатора в топике допускается псевдоним `_self` — топик ответа всегда выводится из аутентифицированного MQTT-username (`extplg_{account_slug}_{plugin_id}`), а не из топика запроса, так что плагин не может попросить платформу ответить в топик другого плагина.

Оба топика уже лежат внутри ACL плагина (`commands/{slug}/…` на запись, `events/{slug}/…` на чтение), поэтому плагин, подписанный на `{prefix}/events/{account_slug}/#`, получает ответы discovery в той же подписке, что и события устройств.

## 2. Конверт

Запрос:

```json
{
  "id": "req-1",
  "method": "platform.list_devices",
  "params": { "product_id": "home", "limit": 20 },
  "ts": 1767000000000
}
```

| Поле | Тип | Обязательно | Примечание |
|---|---|---|---|
| `id` | string | да | `[A-Za-z0-9_.:-]{1,64}`, возвращается в ответе; по нему сопоставляют запрос и ответ |
| `method` | string | да | `platform.hello`, `platform.list_devices`, `platform.get_device`, `platform.list_products`, `platform.list_methods`, `platform.invoke_rpc`; префикс `platform.` можно опустить |
| `params` | object | по методу | параметры метода; отсутствие или `null` равносильны `{}` |
| `ts` | int | нет | метка времени клиента, информационно |

Ответ:

```json
{
  "id": "req-1",
  "ok": true,
  "method": "platform.list_devices",
  "ts": 1767000000123,
  "result": { "items": [], "total": 0, "limit": 20, "has_more": false }
}
```

При ошибке `ok` равно `false`, `result` отсутствует, а `error` содержит `{ "code": "...", "message": "..." }`:

```json
{
  "id": "req-2",
  "ok": false,
  "method": "platform.get_device",
  "ts": 1767000000456,
  "error": { "code": "unknown_device", "message": "home.dev9 not found in this account" }
}
```

Поле `method` в ответе — каноническое имя (с префиксом, в известном написании); неизвестный метод возвращается как был отправлен.

### 2.1 Коды ошибок

| Код | Значение |
|---|---|
| `bad_request` | неверные параметры: не хватает обязательного поля, недопустимое значение перечисления, битый или чужой курсор, неизвестный вид команды |
| `unknown_method` | `method` не входит в шесть методов `platform.*` |
| `unknown_product` | `product_id` не существует в аккаунте плагина |
| `unknown_device` | устройство не существует в аккаунте плагина (устройство чужого аккаунта даёт тот же `unknown_device` и никогда не выдаёт своего существования) |
| `offline` | метод требует живой сессии, а устройство офлайн (`list_methods` с `source=live`, `invoke_rpc` с `wait=true`) |
| `timeout` | устройство не ответило за время ожидания RPC (`list_methods` с `source=live`) |
| `failed` | сбой на стороне платформы: не удалось определить аккаунт плагина, запрос к базе не выполнился, RPC не опубликован, устройство вернуло каталог не-массивом |
| `overloaded` | очередь задач discovery (64 задания) переполнена; повторите позже |
| `rate_limited` | плагин превысил 10 запросов/с (всплеск 20); повторите после короткой паузы |

### 2.2 Когда ответа нет вовсе

Запрос молча отбрасывается (брокер пишет предупреждение в лог), если:

- полезная нагрузка не является JSON, либо `id` отсутствует или не проходит формат выше;
- `method` пуст — но это случай особый: при валидном `id` ответ с `bad_request` **отправляется**;
- цель в топике — не идентификатор самого плагина и не `_self`;
- шина правил выключена (`RULES_BUS_ENABLED=false`).

На любой другой запрос приходит ровно один ответ. Запросы обслуживают два воркера, поэтому ответы на запросы, опубликованные подряд, могут прийти не по порядку — всегда сопоставляйте их по `id`.

## 3. Методы

### 3.1 `platform.hello`

Начинать стоит отсюда. Возвращает версию контракта, список методов, лимиты и собственные топики плагина на шине.

Запрос: `{"id":"h1","method":"platform.hello"}`

```json
{
  "contract": 1,
  "methods": [
    "platform.hello",
    "platform.list_devices",
    "platform.get_device",
    "platform.list_products",
    "platform.list_methods",
    "platform.invoke_rpc"
  ],
  "limits": {
    "page_default": 50,
    "page_max": 200,
    "payload_budget_bytes": 65536,
    "catalog_ttl_sec": 30,
    "rpc_timeout_default_ms": 30000,
    "rpc_timeout_max_ms": 300000
  },
  "bus": {
    "prefix": "platform/v1",
    "events": "platform/v1/events/acme/",
    "commands": "platform/v1/commands/acme/",
    "command_topic": "platform/v1/commands/acme/_platform/temp-alert/discovery",
    "reply_topic": "platform/v1/events/acme/_platform/temp-alert/discovery/reply",
    "reply_qos": 1
  }
}
```

`rpc_timeout_default_ms` отражает `PLATFORM_RPC_DEFAULT_TIMEOUT_MS` (по умолчанию 30000); `rpc_timeout_max_ms` — это `PLATFORM_RPC_MAX_TIMEOUT_MS` (по умолчанию 300000), либо `0`, если потолок не задан.

### 3.2 `platform.list_devices`

Перечисляет устройства аккаунта в компактной проекции.

Параметры запроса:

| Параметр | Тип | Примечание |
|---|---|---|
| `product_id` | string | точный фильтр по идентификатору продукта |
| `status` | string | `online` / `offline` |
| `tag` | string | устройства с данным тегом |
| `q` | string | подстрока в device ID, имени или product ID |
| `transport` | string | `mqtt`, `coap` или `none` (нет живой сессии); иное значение — `bad_request` |
| `sort` | string | `device_id`, `name`, `product`, `status`, `fw_version`, `last_seen`, `updated`; пусто — сначала недавно обновлённые |
| `dir` | string | `desc` — по убыванию; любое другое значение — по возрастанию |
| `limit` | int | по умолчанию 50, ограничивается сверху 200 |
| `cursor` | string | `next_cursor` предыдущей страницы |

Результат:

```json
{
  "items": [
    {
      "product_id": "home",
      "device_id": "dev1",
      "name": "Hall sensor",
      "status": "online",
      "enabled": true,
      "transports": ["mqtt"],
      "fw_version": "1.4.0",
      "last_seen_at": 1767000000000,
      "tags": ["lab"],
      "features": ["temp", "humid"]
    }
  ],
  "total": 42,
  "limit": 20,
  "has_more": true,
  "next_cursor": "eyJvIjoyMCwgInMiOiJkZXZpY2VfaWQiLCAiZCI6ZmFsc2UsICJmIjoi..."
}
```

`features` берётся из reported-атрибута устройства `features`, приводится к нижнему регистру и обрезается по пробелам. `transports` перечисляет только живые сессии (`mqtt`, `coap`); у офлайн-устройства список пуст. `total` — число устройств, подходящих под фильтры, независимо от пагинации. Отключённые устройства попадают в выдачу с `enabled: false`.

### 3.3 `platform.get_device`

Одно устройство целиком: сводка выше плюс описание, полные карты атрибутов `reported` и `desired`, объявленные RPC-методы продукта и сведения о текущем подключении.

Запрос: `{"id":"g1","method":"platform.get_device","params":{"product_id":"home","device_id":"dev1"}}`

```json
{
  "product_id": "home",
  "device_id": "dev1",
  "name": "Hall sensor",
  "status": "online",
  "enabled": true,
  "transports": ["mqtt"],
  "fw_version": "1.4.0",
  "last_seen_at": 1767000000000,
  "tags": ["lab"],
  "features": ["temp"],
  "description": "Hallway climate node",
  "reported": {
    "features": ["Temp"],
    "temp": 21.5,
    "nested": { "a": 1 }
  },
  "desired": { "interval": 5 },
  "methods": [
    { "name": "set_led", "label": "LED", "params": [ { "name": "on", "type": "boolean" } ] },
    { "name": "rpc-list", "label": "RPC list", "description": "Built-in firmware method catalog (alias rpc_list). Not user-registerable." }
  ],
  "connection": {
    "client_id": "home.dev1",
    "username": "home.dev1",
    "broker_host": "192.168.1.22",
    "broker_port": 1883,
    "broker_ws_url": "ws://192.168.1.22:8083/",
    "broker_ws_port": 8083,
    "coap_enabled": false,
    "coap_port": 5683,
    "coap_dtls_port": 5684,
    "topic_style": "short",
    "token_prefix": "cog_…",
    "note": "…",
    "mqtt_session": null,
    "coap_session": null
  }
}
```

`reported` и `desired` — всегда объекты (пустой `{}`, если атрибутов нет). `methods` — схема продукта, то есть тот же список, что `list_methods` с `source=schema`, вместе со встроенными методами вроде `rpc-list`. `connection` повторяет карточку подключения устройства в дашборде: идентичность, адреса брокера, стиль топиков, префикс токена и живые объекты сессий (`mqtt_session`, `coap_session`), когда устройство подключено. `token_prefix` — префикс, а не сам токен. Этот ответ не подрезается под бюджет 64 КиБ.

### 3.4 `platform.list_products`

Продукты аккаунта с объявленной схемой методов, в порядке по имени.

Параметры: `limit` (по умолчанию 50, максимум 200), `cursor`.

```json
{
  "items": [
    {
      "product_id": "home",
      "name": "Home",
      "description": "Climate nodes",
      "methods": [
        { "name": "set_led", "label": "LED", "params": [ { "name": "on", "type": "boolean" } ] },
        { "name": "rpc-list", "label": "RPC list", "description": "Built-in firmware method catalog (alias rpc_list). Not user-registerable." }
      ]
    }
  ],
  "total": 2,
  "limit": 50,
  "has_more": false
}
```

### 3.5 `platform.list_methods`

Каталог RPC-методов продукта: либо из определения продукта (`schema`), либо живой, из прошивки устройства (`live` — ответ на `rpc-list` «по воздуху»).

| Параметр | Тип | Примечание |
|---|---|---|
| `product_id` | string | обязательно |
| `device_id` | string | обязателен для `source=live`; для `auto`/`schema` необязателен |
| `source` | string | `schema`, `live` или `auto` (по умолчанию `auto`) |
| `timeout_ms` | int | ожидание RPC для `live`, ограничивается так же, как у `invoke_rpc` (см. ниже) |
| `fresh` | bool | обойти 30-секундный кэш живого каталога |

Поведение:

- `schema` никогда не обращается к устройству; возвращает объявленные методы продукта.
- `auto` спрашивает живое устройство, когда передан `device_id` и устройство онлайн, а иначе откатывается на схему. В ответе тогда `source: "schema"` и `degraded` с причиной: `no device_id`, `offline`, `timeout`, `rpc_failed`.
- `live` требует `device_id`; офлайн-устройство — ошибка `offline`, неотвеченный `rpc-list` — `timeout`, ответ не-массивом — `failed`.
- Успешный живой каталог кэшируется на устройство на 30 секунд (до 512 устройств). Следующий вызов live/auto в пределах TTL вернёт закэшированный массив с `cached: true` и `cached_at` (эпоха в миллисекундах), не трогая устройство; `fresh: true` заставляет запросить `rpc-list` заново.

Результат:

```json
{
  "product_id": "home",
  "device_id": "dev1",
  "source": "live",
  "methods": [ { "name": "set_led", "params": [ { "name": "on", "type": "boolean" } ] } ],
  "cached": false
}
```

`methods` — всегда JSON-массив. Для `source: "schema"` это определения методов продукта; для `source: "live"` — массив, который прошивка вернула на `rpc-list` (обычно записи с `name`, возможно `key` и `params`).

### 3.6 `platform.invoke_rpc`

Вызывает RPC-метод на устройстве. Это та же машинерия, что у REST API и MCP: вызов попадает в `rpc_calls` с `correlation_id = "extplg:{plugin_id}"`, а ответ устройства дублируется событием `rpc/result` на шине правил с этим же correlation ID.

| Параметр | Тип | Примечание |
|---|---|---|
| `product_id` | string | обязательно |
| `device_id` | string | обязательно |
| `method` | string | обязательно |
| `params` | object | параметры метода, передаются как есть |
| `timeout_ms` | int | сколько платформа ждёт ответа устройства; `<= 0` — берётся `PLATFORM_RPC_DEFAULT_TIMEOUT_MS`, большие значения ограничиваются `PLATFORM_RPC_MAX_TIMEOUT_MS` |
| `wait` | bool | по умолчанию `true`; `false` возвращает ответ сразу после постановки вызова в очередь |

При `wait: false` устройству не обязательно быть онлайн; результат:

```json
{ "request_id": 1042, "status": "pending", "accepted": true, "code": 0 }
```

Замкнуть цикл можно по событию `rpc/result` на шине событий (сопоставляя `correlation_id` и `request_id`) или повторным `invoke_rpc` позже.

При `wait: true` (по умолчанию) устройство должно быть онлайн (иначе `offline`), а ответ повторяет строку `rpc_calls`:

```json
{
  "request_id": 1043,
  "status": "ok",
  "code": 0,
  "message": "ok",
  "data": { "done": true }
}
```

Замечания:

- Устройство, не ответившее вовремя, даёт **успешный ответ discovery** с `status: "timeout"`, `code: 408`, `message: "timeout"` — это RPC не дождался устройства, а не discovery-вызов.
- Устройство, ответившее ненулевым кодом RPC, даёт `status: "error"` с этим `code` и `message`.
- `data` присутствует, только если устройство вернуло данные.

## 4. Пагинация, курсоры и бюджет ответа

Все списочные методы принимают `limit` и `cursor` и возвращают `total`, `has_more` и (при `has_more: true`) `next_cursor`. Курсор нужно вернуть без изменений вместе с **теми же** фильтрами, `sort` и `dir`: это непрозрачная base64-строка, содержащая смещение и отпечаток запроса. Если предъявить его с другими фильтром, сортировкой или направлением, будет `bad_request`; битый курсор — тоже. Чтобы сменить запрос, начните заново без курсора.

Списочные ответы подрезаются под бюджет кадра 64 КиБ: хвостовые элементы отбрасываются, пока сериализованный ответ не уместится, выставляется `has_more`, а `next_cursor` указывает на первый отброшенный элемент — так обход по курсорам посещает каждое совпадение ровно один раз и без пропусков. Если один элемент сам превышает бюджет, он всё равно возвращается страницей из одного элемента. Ответы `get_device` не подрезаются.

`list_devices` с фильтром `transport` пагинирует по живым сессиям в памяти, поэтому его порядок устойчив лишь настолько, насколько устойчива таблица сессий в пределах одного прохода; не храните курсор с `transport` через долгие паузы.

## 5. Доставка, троттлинг и лимиты

| Лимит | Значение | При превышении |
|---|---|---|
| Воркеры | 2, запускаются лениво при первом запросе | — |
| Очередь | 64 задания | немедленный ответ `overloaded` |
| Частота | 10 запросов/с на плагин, всплеск 20 | ответ `rate_limited` |
| Кэш живого каталога | TTL 30 с, 512 устройств | вытесняется самая старая запись |
| Размер ответа | 64 КиБ для списков | элементы подрезаются, курсор сдвигается |

Задачи discovery выполняются вне цикла чтения брокера: живой запрос каталога ждёт `rpc-list` по воздуху и не должен тормозить клиента, опубликовавшего запрос. Таймаут задания — наибольшее из 30 с, `PLATFORM_RPC_DEFAULT_TIMEOUT_MS` и `PLATFORM_RPC_MAX_TIMEOUT_MS`, плюс 5 с.

Область видимости строго ограничена аккаунтом плагина: аккаунт определяется по MQTT-username, и каждый запрос фильтруется по аккаунту. Устройства других аккаунтов невидимы и неотличимы от несуществующих (`unknown_device` / `unknown_product`).

## 6. Ответ регистрации

`POST /api/v1/plugins/external` теперь включает блок discovery рядом с учётными данными, так что свежезарегистрированному плагину не нужен даже начальный запрос hello:

```json
{
  "ok": true,
  "id": "temp-alert",
  "mqtt_user": "extplg_acme_temp-alert",
  "mqtt_pass": "ext_plg_3f9c…",
  "mqtt_port": 1883,
  "mqtt_host": "192.168.1.22",
  "mqtt_ws": "ws://192.168.1.22:8083/",
  "rules_bus": "platform/v1",
  "discovery": {
    "contract": 1,
    "command_topic": "platform/v1/commands/acme/_platform/temp-alert/discovery",
    "reply_topic": "platform/v1/events/acme/_platform/temp-alert/discovery/reply",
    "methods": [
      "platform.hello",
      "platform.list_devices",
      "platform.get_device",
      "platform.list_products",
      "platform.list_methods",
      "platform.invoke_rpc"
    ]
  }
}
```

Плагин, у которого сохранены только учётные данные, может вызвать `platform.hello` за той же информацией либо вывести топики из `mqtt_user` (`extplg_{account_slug}_{plugin_id}`) и `rules_bus`.

## 7. Пример клиента (Python, paho-mqtt)

Минимальный клиент: подписывается на поддерево событий, шлёт запросы discovery и ждёт ответы по `id`.

```python
import json, threading, time, uuid
import paho.mqtt.client as mqtt

MQTT_HOST, MQTT_PORT = "192.168.1.22", 1883
MQTT_USER, MQTT_PASS = "extplg_acme_temp-alert", "ext_plg_3f9c…"
PREFIX = "platform/v1"
SLUG, PLUGIN_ID = MQTT_USER[len("extplg_"):].split("_", 1)

CMD_TOPIC = f"{PREFIX}/commands/{SLUG}/_platform/{PLUGIN_ID}/discovery"
REPLY_PREFIX = f"{PREFIX}/events/{SLUG}/_platform/{PLUGIN_ID}/discovery/reply"

pending = {}
lock = threading.Lock()

def on_message(client, userdata, msg):
    if msg.topic != REPLY_PREFIX:
        return  # сюда же приходят события устройств с events/{slug}/#
    rep = json.loads(msg.payload)
    with lock:
        ev = pending.get(rep.get("id"))
    if ev:
        ev["reply"] = rep
        ev["done"].set()

client = mqtt.Client(mqtt.CallbackAPIVersion.VERSION2)
client.username_pw_set(MQTT_USER, MQTT_PASS)
client.on_message = on_message
client.connect(MQTT_HOST, MQTT_PORT, 60)
client.subscribe(f"{PREFIX}/events/{SLUG}/#", qos=1)
client.loop_start()

def call(method, params=None, timeout=35):
    rid = "p-" + uuid.uuid4().hex[:12]
    ev = {"done": threading.Event()}
    with lock:
        pending[rid] = ev
    try:
        body = {"id": rid, "method": method, "params": params or {}, "ts": int(time.time() * 1000)}
        client.publish(CMD_TOPIC, json.dumps(body), qos=1)
        if not ev["done"].wait(timeout):
            raise TimeoutError(f"{method} {rid}: no reply")
    finally:
        with lock:
            pending.pop(rid, None)
    rep = ev["reply"]
    if not rep.get("ok"):
        err = rep.get("error", {})
        raise RuntimeError(f"{method}: {err.get('code')}: {err.get('message')}")
    return rep["result"]

hello = call("platform.hello")
print("contract", hello["contract"], "methods", hello["methods"])

# Обход всех устройств по страницам.
devices, cursor = [], None
while True:
    params = {"limit": 50}
    if cursor:
        params["cursor"] = cursor
    page = call("platform.list_devices", params)
    devices += page["items"]
    if not page["has_more"]:
        break
    cursor = page["next_cursor"]

if devices:
    pid, did = devices[0]["product_id"], devices[0]["device_id"]
    detail = call("platform.get_device", {"product_id": pid, "device_id": did})
    print(did, "online" if detail["status"] == "online" else "offline",
          "reported:", list(detail["reported"]))

    # Схема доступна всегда; auto/live спрашивает прошивку, когда устройство онлайн.
    catalog = call("platform.list_methods", {"product_id": pid, "device_id": did})
    print("methods from", catalog["source"], catalog.get("degraded", ""), catalog["methods"])

    # Без ожидания, подтверждение придёт событием rpc/result.
    res = call("platform.invoke_rpc", {
        "product_id": pid, "device_id": did, "method": "set_led",
        "params": {"on": True}, "wait": False,
    })
    print("queued rpc", res["request_id"], res["status"])
```

Фильтр ответов discovery держите точным (`REPLY_PREFIX`): события устройств на `events/{slug}/#` приходят в ту же подписку, как и события других плагинов того же аккаунта при более широкой подписке.

## 8. Связанная документация

| Документ | О чём |
|---|---|
| [06-automation.md](06-automation.md) | Топики шины правил, события, команды |
| [08-external-plugins.md](08-external-plugins.md) | Регистрация плагинов, MQTT-учётные данные, ACL |
| [09-product-schema.md](09-product-schema.md) | Методы продукта и формат `rpc-list` |
| [10-mcp.md](10-mcp.md) | Те же операции через инструменты MCP |
