# External plugin discovery

[Русская версия](../ru/20-external-plugin-discovery.md)

An external plugin already hears every event of its account on the rules bus and can address a device through the commands subtree — but only if it already knows the product, device and RPC method names. This page is the integration contract for asking: `platform.*` requests over the same MQTT rules bus let a plugin enumerate its devices and products, read full reported and desired attributes, list declared and live RPC methods, and invoke RPC — without a second credential, API token or ACL change. The contract is implemented in `internal/services/discovery.go`, `internal/mqtt/discovery.go` and `internal/protocol/topics.go`; the topic layout and event shapes of the bus itself are in [06-automation.md](06-automation.md), and plugin registration in [08-external-plugins.md](08-external-plugins.md).

## 1. At a glance

| Item | Value |
|---|---|
| Request topic | `{prefix}/commands/{account_slug}/_platform/{plugin_id}/discovery` |
| Reply topic | `{prefix}/events/{account_slug}/_platform/{plugin_id}/discovery/reply` |
| `{prefix}` | `RULES_BUS_PREFIX`, default `platform/v1` |
| Transport | MQTT, rules bus enabled (`RULES_BUS_ENABLED`, default `true`) |
| Credentials | the plugin's own `mqtt_user` / `mqtt_pass` from registration |
| Reply QoS | 1 (never retained) |
| Envelope | one JSON object per publish, one reply per request, correlated by `id` |
| Paging | cursor-based, `limit` default 50, max 200 |
| Reply budget | list frames are trimmed to 64 KiB; single-device frames are not trimmed |
| Rate limit | 10 requests/s per plugin, burst 20 |
| Contract version | `1` (reported by `platform.hello`) |

`_platform` is a reserved pseudo-product: real product and device IDs match `[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}`, and the leading underscore can never collide with one. Instead of the plugin's own ID in the topic, `_self` is also accepted as an alias — the reply topic is always derived from the authenticated MQTT username (`extplg_{account_slug}_{plugin_id}`), never from the request topic, so a plugin cannot ask the platform to answer into another plugin's topic.

Both topics already sit inside the plugin's ACL (`commands/{slug}/…` for publishing, `events/{slug}/…` for subscribing), so a plugin that subscribes to `{prefix}/events/{account_slug}/#` receives discovery replies on the same subscription as device events.

## 2. Envelope

Request:

```json
{
  "id": "req-1",
  "method": "platform.list_devices",
  "params": { "product_id": "home", "limit": 20 },
  "ts": 1767000000000
}
```

| Field | Type | Required | Notes |
|---|---|---|---|
| `id` | string | yes | `[A-Za-z0-9_.:-]{1,64}`, echoed in the reply; correlate by it |
| `method` | string | yes | `platform.hello`, `platform.list_devices`, `platform.get_device`, `platform.list_products`, `platform.list_methods`, `platform.invoke_rpc`; the `platform.` prefix may be omitted |
| `params` | object | per method | method-specific; omitted or `null` means `{}` |
| `ts` | int | no | client timestamp, informational |

Reply:

```json
{
  "id": "req-1",
  "ok": true,
  "method": "platform.list_devices",
  "ts": 1767000000123,
  "result": { "items": [], "total": 0, "limit": 20, "has_more": false }
}
```

On failure `ok` is `false`, `result` is absent and `error` carries `{ "code": "...", "message": "..." }`:

```json
{
  "id": "req-2",
  "ok": false,
  "method": "platform.get_device",
  "ts": 1767000000456,
  "error": { "code": "unknown_device", "message": "home.dev9 not found in this account" }
}
```

`method` in a reply is the canonical name (with prefix, known spelling); an unknown method is echoed as sent.

### 2.1 Error codes

| Code | Meaning |
|---|---|
| `bad_request` | invalid params: missing required field, bad enum value, malformed or stale cursor, unknown command kind |
| `unknown_method` | `method` is not one of the six `platform.*` methods |
| `unknown_product` | `product_id` does not exist in the plugin's account |
| `unknown_device` | device does not exist in the plugin's account (another account's device yields the same `unknown_device`, never a hint that it exists) |
| `offline` | a method that requires a live session was asked for an offline device (`list_methods` with `source=live`, `invoke_rpc` with `wait=true`) |
| `timeout` | the device did not answer within the RPC wait (`list_methods` with `source=live`) |
| `failed` | platform-side failure: the plugin's account could not be resolved, the query failed, RPC was not published, the device returned a non-array catalog |
| `overloaded` | the discovery worker queue (64 jobs) is full; retry later |
| `rate_limited` | the plugin exceeded 10 requests/s (burst 20); retry after a short pause |

### 2.2 Frames that get no reply

A request is dropped silently (the broker logs a warning) when:

- the payload is not JSON, or `id` is missing or fails the format above;
- `method` is empty — this one is different: a reply with `bad_request` **is** sent when the `id` is valid;
- the topic target is neither the plugin's own ID nor `_self`;
- the rules bus is disabled (`RULES_BUS_ENABLED=false`).

Every other request gets exactly one reply. Requests are served by two workers, so replies to requests published back to back may arrive out of order — always correlate by `id`.

## 3. Methods

### 3.1 `platform.hello`

Start here. Returns the contract version, the method list, limits and the plugin's own bus topics.

Request: `{"id":"h1","method":"platform.hello"}`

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

`rpc_timeout_default_ms` follows `PLATFORM_RPC_DEFAULT_TIMEOUT_MS` (default 30000); `rpc_timeout_max_ms` is `PLATFORM_RPC_MAX_TIMEOUT_MS` (default 300000), or `0` when no ceiling is configured.

### 3.2 `platform.list_devices`

Enumerates the account's devices with a compact projection.

Request params:

| Param | Type | Notes |
|---|---|---|
| `product_id` | string | exact product ID filter |
| `status` | string | `online` / `offline` |
| `tag` | string | devices carrying this tag |
| `q` | string | substring match on device ID, name or product ID |
| `transport` | string | `mqtt`, `coap` or `none` (no live session); anything else is `bad_request` |
| `sort` | string | `device_id`, `name`, `product`, `status`, `fw_version`, `last_seen`, `updated`; empty = most recently updated first |
| `dir` | string | `desc` for descending; anything else ascending |
| `limit` | int | default 50, clamped to 200 |
| `cursor` | string | `next_cursor` from the previous page |

Result:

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

`features` comes from the device's reported attribute `features`, lowercased and trimmed. `transports` lists live sessions only (`mqtt`, `coap`); an offline device has none. `total` is the count of devices matching the filters, independent of paging. Disabled devices are included with `enabled: false`.

### 3.3 `platform.get_device`

One device in full: the summary above plus description, complete `reported` and `desired` attribute maps, the product's declared RPC methods and live connection details.

Request: `{"id":"g1","method":"platform.get_device","params":{"product_id":"home","device_id":"dev1"}}`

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

`reported` and `desired` are always objects (empty `{}` when the device has none). `methods` is the product schema — the same list `list_methods` returns with `source=schema`, with built-ins such as `rpc-list` merged in. `connection` mirrors the device connection card in the dashboard: identity, broker endpoints, topic style, token prefix, and live session objects (`mqtt_session`, `coap_session`) when connected. `token_prefix` is a prefix, never the token itself. This reply is not trimmed to the 64 KiB budget.

### 3.4 `platform.list_products`

Products of the account with their declared method schema, ordered by name.

Params: `limit` (default 50, max 200), `cursor`.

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

The RPC method catalog for a product, either from the product definition (`schema`) or live from a device's firmware (`live`, answered to `rpc-list` over the air).

| Param | Type | Notes |
|---|---|---|
| `product_id` | string | required |
| `device_id` | string | required for `source=live`; optional for `auto`/`schema` |
| `source` | string | `schema`, `live` or `auto` (default `auto`) |
| `timeout_ms` | int | RPC wait for `live`, clamped like any RPC (see `invoke_rpc`) |
| `fresh` | bool | bypass the 30 s live catalog cache |

Behaviour:

- `schema` never touches a device; it returns the product's declared methods.
- `auto` asks the live device when `device_id` is given and the device is online, and falls back to the schema otherwise. The reply then has `source: "schema"` and `degraded` explaining why: `no device_id`, `offline`, `timeout`, `rpc_failed`.
- `live` requires `device_id`; an offline device is an `offline` error, an unanswered `rpc-list` is `timeout`, a non-array answer is `failed`.
- A successful live catalog is cached per device for 30 seconds (up to 512 devices). The next live/auto call within the TTL returns the cached array with `cached: true` and `cached_at` (epoch ms) without touching the device; `fresh: true` forces a new `rpc-list`.

Result:

```json
{
  "product_id": "home",
  "device_id": "dev1",
  "source": "live",
  "methods": [ { "name": "set_led", "params": [ { "name": "on", "type": "boolean" } ] } ],
  "cached": false
}
```

`methods` is always a JSON array. For `source: "schema"` it holds product method definitions; for `source: "live"` it is the array the firmware returned to `rpc-list` (typically entries with `name`, optional `key`, `params`).

### 3.6 `platform.invoke_rpc`

Invokes an RPC method on a device. This is the same machinery the REST API and MCP use: the call lands in `rpc_calls` with `correlation_id = "extplg:{plugin_id}"` and the device's answer is also fanned out as an `rpc/result` rules-bus event carrying that correlation ID.

| Param | Type | Notes |
|---|---|---|
| `product_id` | string | required |
| `device_id` | string | required |
| `method` | string | required |
| `params` | object | method params, passed through as-is |
| `timeout_ms` | int | how long the platform waits for the device answer; `<= 0` uses `PLATFORM_RPC_DEFAULT_TIMEOUT_MS`, larger values are clamped to `PLATFORM_RPC_MAX_TIMEOUT_MS` |
| `wait` | bool | default `true`; `false` returns as soon as the call is queued |

With `wait: false` the device need not be online; the result is:

```json
{ "request_id": 1042, "status": "pending", "accepted": true, "code": 0 }
```

Close the loop from the `rpc/result` event on the events bus (match `correlation_id` and `request_id`) or by calling `invoke_rpc` again later.

With `wait: true` (default) the device must be online (`offline` otherwise), and the reply mirrors the `rpc_calls` row:

```json
{
  "request_id": 1043,
  "status": "ok",
  "code": 0,
  "message": "ok",
  "data": { "done": true }
}
```

Notes:

- A device that does not answer in time is reported as a **successful discovery reply** with `status: "timeout"`, `code: 408`, `message: "timeout"` — the RPC itself timed out, the discovery call did not.
- A device that answers with a non-zero RPC code yields `status: "error"` with that `code` and `message`.
- `data` is present only when the device returned data.

## 4. Paging, cursors and the reply budget

All list methods take `limit` and `cursor` and return `total`, `has_more` and (when `has_more` is true) `next_cursor`. Pass the cursor back unchanged together with the **same** filters, `sort` and `dir`; the cursor is opaque base64 and carries the offset plus a fingerprint of the query. Presenting it with a changed filter, sort or direction is a `bad_request`, as is a malformed cursor. To change the query, start again without a cursor.

List replies are trimmed to fit the 64 KiB frame budget: trailing items are dropped until the serialised reply fits, `has_more` is set, and `next_cursor` points at the first dropped item — so following cursors visits every match exactly once with no gaps. If a single item alone exceeds the budget it is still returned as a one-item page. `get_device` replies are not trimmed.

`list_devices` with a `transport` filter pages over live sessions held in memory, so its ordering is only as stable as the live session table within one paging run; do not hold a `transport` cursor across long pauses.

## 5. Delivery, throttling and limits

| Limit | Value | On breach |
|---|---|---|
| Workers | 2, started lazily on first request | — |
| Queue | 64 jobs | `overloaded` reply, immediately |
| Rate | 10 requests/s per plugin, burst 20 | `rate_limited` reply |
| Live catalog cache | 30 s TTL, 512 devices | oldest entry evicted |
| Reply size | 64 KiB for lists | items trimmed, cursor advanced |

Discovery jobs run outside the broker read loop: a live catalog lookup waits for an over-the-air `rpc-list` and must never stall the client that published the request. The job timeout is the larger of 30 s, `PLATFORM_RPC_DEFAULT_TIMEOUT_MS` and `PLATFORM_RPC_MAX_TIMEOUT_MS`, plus 5 s.

Scope is strictly the plugin's own account: the account is resolved from the MQTT username, and every lookup is account-filtered. Devices of other accounts are invisible and indistinguishable from non-existent ones (`unknown_device` / `unknown_product`).

## 6. Registration response

`POST /api/v1/plugins/external` now includes the discovery block next to the credentials, so a freshly registered plugin needs no discovery bootstrap request:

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

Plugins that only have credentials saved can call `platform.hello` to get the same information, or derive the topics from `mqtt_user` (`extplg_{account_slug}_{plugin_id}`) and `rules_bus`.

## 7. Client example (Python, paho-mqtt)

A minimal client that subscribes to its events subtree, sends discovery requests and waits for replies by `id`:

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
        return  # device events on events/{slug}/# arrive here too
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

# Page through every device.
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

    # Schema is always available; auto/live asks the firmware when online.
    catalog = call("platform.list_methods", {"product_id": pid, "device_id": did})
    print("methods from", catalog["source"], catalog.get("degraded", ""), catalog["methods"])

    # Fire and forget, then confirm through rpc/result events.
    res = call("platform.invoke_rpc", {
        "product_id": pid, "device_id": did, "method": "set_led",
        "params": {"on": True}, "wait": False,
    })
    print("queued rpc", res["request_id"], res["status"])
```

Keep the discovery reply filter exact (`REPLY_PREFIX`): device events on `events/{slug}/#` share the same subscription, as do other plugins of the same account if you subscribe wider.

## 8. Related documentation

| Doc | What |
|---|---|
| [06-automation.md](06-automation.md) | Rules bus topics, events, commands |
| [08-external-plugins.md](08-external-plugins.md) | Plugin registration, MQTT credentials, ACL |
| [09-product-schema.md](09-product-schema.md) | Product methods and the `rpc-list` format |
| [10-mcp.md](10-mcp.md) | The same operations through MCP tools |
