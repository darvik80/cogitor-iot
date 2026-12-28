package services

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"cogitor-iot/internal/config"
	"cogitor-iot/internal/db"
	"cogitor-iot/internal/models"
)

func discoveryCall(t *testing.T, plat *Platform, accountID int64, slug, method string, params any) *DiscoveryReply {
	t.Helper()
	req := DiscoveryRequest{ID: "req-1", Method: method}
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		req.Params = raw
	}
	return plat.HandleDiscovery(context.Background(), accountID, slug, "bot", req)
}

func discoveryResult[T any](t *testing.T, rep *DiscoveryReply) T {
	t.Helper()
	if rep == nil || !rep.OK {
		t.Fatalf("expected ok reply, got %+v", rep)
	}
	raw, err := json.Marshal(rep.Result)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode result: %v (%s)", err, raw)
	}
	return out
}

func expectDiscoveryErr(t *testing.T, rep *DiscoveryReply, code string) {
	t.Helper()
	if rep == nil || rep.OK || rep.Error == nil {
		t.Fatalf("expected error %q, got %+v", code, rep)
	}
	if rep.Error.Code != code {
		t.Fatalf("error code = %q, want %q (%s)", rep.Error.Code, code, rep.Error.Message)
	}
	if rep.ID != "req-1" {
		t.Errorf("reply id = %q, want req-1", rep.ID)
	}
}

func markOnline(t *testing.T, plat *Platform, d *models.Device) {
	t.Helper()
	if _, err := plat.DB.Exec(`UPDATE devices SET status='online', last_seen_at=? WHERE id=?`, db.NowMS(), d.ID); err != nil {
		t.Fatal(err)
	}
	d.Status = "online"
}

// awaitPubContaining waits for a fakePub message whose payload contains substr
// and returns its index and body.
func awaitPubContaining(t *testing.T, pub *fakePub, from int, substr string) (int, []byte) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		pub.mu.Lock()
		for i := from; i < len(pub.out); i++ {
			if strings.Contains(string(pub.out[i].payload), substr) {
				body := append([]byte(nil), pub.out[i].payload...)
				pub.mu.Unlock()
				return i, body
			}
		}
		n := len(pub.out)
		pub.mu.Unlock()
		from = n
		if time.Now().After(deadline) {
			t.Fatalf("no downlink containing %q", substr)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func pubLen(pub *fakePub) int {
	pub.mu.Lock()
	defer pub.mu.Unlock()
	return len(pub.out)
}

func TestDiscoveryHello(t *testing.T) {
	cfg := config.Config{
		Rules: config.RulesBusConfig{Prefix: "platform/v1"},
		Platform: config.PlatformConfig{
			RPCDefaultTimeout: 12 * time.Second,
			RPCMaxTimeout:     60 * time.Second,
		},
	}
	plat := newTestPlatform(t, cfg)
	rep := discoveryCall(t, plat, 1, "default", "platform.hello", nil)
	got := discoveryResult[map[string]any](t, rep)
	if got["contract"] != float64(1) {
		t.Errorf("contract = %v, want 1", got["contract"])
	}
	methods, _ := got["methods"].([]any)
	if len(methods) != len(DiscoveryMethods()) {
		t.Errorf("methods = %v", got["methods"])
	}
	limits, _ := got["limits"].(map[string]any)
	if limits["page_default"] != float64(DiscoveryPageDefault) || limits["page_max"] != float64(DiscoveryPageMax) {
		t.Errorf("limits = %v", limits)
	}
	if limits["payload_budget_bytes"] != float64(DiscoveryPayloadBudget) {
		t.Errorf("payload budget = %v", limits["payload_budget_bytes"])
	}
	if limits["rpc_timeout_default_ms"] != float64(12000) || limits["rpc_timeout_max_ms"] != float64(60000) {
		t.Errorf("rpc limits = %v", limits)
	}
	bus, _ := got["bus"].(map[string]any)
	if bus["command_topic"] != "platform/v1/commands/default/_platform/bot/discovery" {
		t.Errorf("command_topic = %v", bus["command_topic"])
	}
	if bus["reply_topic"] != "platform/v1/events/default/_platform/bot/discovery/reply" {
		t.Errorf("reply_topic = %v", bus["reply_topic"])
	}
	if bus["reply_qos"] != float64(1) {
		t.Errorf("reply_qos = %v", bus["reply_qos"])
	}
}

func TestDiscoveryParseEnvelope(t *testing.T) {
	if req, rep := ParseDiscoveryRequest([]byte(`not json`)); req != nil || rep != nil {
		t.Fatalf("invalid json should drop: %+v %+v", req, rep)
	}
	if req, rep := ParseDiscoveryRequest([]byte(`{"method":"platform.hello"}`)); req != nil || rep != nil {
		t.Fatalf("missing id should drop: %+v %+v", req, rep)
	}
	if req, rep := ParseDiscoveryRequest([]byte(`{"id":"bad id!","method":"platform.hello"}`)); req != nil || rep != nil {
		t.Fatalf("bad id should drop: %+v %+v", req, rep)
	}
	req, rep := ParseDiscoveryRequest([]byte(`{"id":"a1","method":"  "}`))
	if req == nil || rep == nil || rep.OK || rep.Error == nil || rep.Error.Code != DiscErrBadRequest {
		t.Fatalf("missing method: %+v %+v", req, rep)
	}
	req, rep = ParseDiscoveryRequest([]byte(`{"id":"a1","method":"platform.hello"}`))
	if req == nil || rep != nil {
		t.Fatalf("valid envelope: %+v %+v", req, rep)
	}
}

func TestDiscoveryUnknownMethodAndShortNames(t *testing.T) {
	plat := newTestPlatform(t, config.Config{})
	rep := discoveryCall(t, plat, 1, "default", "platform.nope", nil)
	expectDiscoveryErr(t, rep, DiscErrUnknownMethod)
	if rep.Method != "platform.nope" {
		t.Errorf("method echo = %q", rep.Method)
	}
	// The platform. prefix is optional.
	rep = discoveryCall(t, plat, 1, "default", "hello", nil)
	if !rep.OK || rep.Method != "platform.hello" {
		t.Fatalf("short method name: %+v", rep)
	}
	// A plugin without an account is rejected, not silently scoped to account 0.
	rep = discoveryCall(t, plat, 0, "default", "platform.hello", nil)
	expectDiscoveryErr(t, rep, DiscErrFailed)
}

func TestDiscoveryListDevicesCursorAndFeatures(t *testing.T) {
	plat := newTestPlatform(t, config.Config{})
	if _, err := plat.CreateProduct(1, ProductInput{ProductID: "home", Name: "Home"}); err != nil {
		t.Fatal(err)
	}
	var devs []*models.Device
	for _, id := range []string{"dev-a", "dev-b", "dev-c"} {
		d, _, err := plat.CreateDevice(1, DeviceInput{ProductID: "home", DeviceID: id, Name: "Name " + id, Tags: []string{"lab"}})
		if err != nil {
			t.Fatal(err)
		}
		devs = append(devs, d)
	}
	if err := plat.MergeReported(devs[0], map[string]any{"features": []string{"Temp", " Humid "}}); err != nil {
		t.Fatal(err)
	}
	markOnline(t, plat, devs[0])

	// A second account keeps its own devices; paging on account 1 must not see them.
	if _, err := plat.DB.Exec(`INSERT INTO accounts(id, slug, name, status, created_at, updated_at) VALUES(2, 'other', 'Other', 'active', ?, ?)`, db.NowMS(), db.NowMS()); err != nil {
		t.Fatal(err)
	}
	if _, err := plat.CreateProduct(2, ProductInput{ProductID: "other", Name: "Other"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := plat.CreateDevice(2, DeviceInput{ProductID: "other", DeviceID: "x1"}); err != nil {
		t.Fatal(err)
	}

	params := map[string]any{"sort": "device_id", "limit": 2}
	page1 := discoveryResult[DiscoveryDevicePage](t, discoveryCall(t, plat, 1, "default", "platform.list_devices", params))
	if page1.Total != 3 || len(page1.Items) != 2 || !page1.HasMore || page1.NextCursor == "" {
		t.Fatalf("page1 = %+v", page1)
	}
	if page1.Items[0].DeviceID != "dev-a" || page1.Items[1].DeviceID != "dev-b" {
		t.Fatalf("page1 order = %s, %s", page1.Items[0].DeviceID, page1.Items[1].DeviceID)
	}
	if got := page1.Items[0].Features; len(got) != 2 || got[0] != "temp" || got[1] != "humid" {
		t.Errorf("features = %v", got)
	}
	if page1.Items[0].Status != "online" || !page1.Items[0].Enabled {
		t.Errorf("summary = %+v", page1.Items[0])
	}
	if page1.Items[1].Status != "offline" {
		t.Errorf("dev-b status = %q", page1.Items[1].Status)
	}

	params2 := map[string]any{"sort": "device_id", "limit": 2, "cursor": page1.NextCursor}
	page2 := discoveryResult[DiscoveryDevicePage](t, discoveryCall(t, plat, 1, "default", "platform.list_devices", params2))
	if page2.Total != 3 || len(page2.Items) != 1 || page2.Items[0].DeviceID != "dev-c" || page2.HasMore || page2.NextCursor != "" {
		t.Fatalf("page2 = %+v", page2)
	}

	// Same cursor with a changed filter is rejected.
	bad := map[string]any{"sort": "device_id", "limit": 2, "cursor": page1.NextCursor, "q": "dev"}
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.list_devices", bad), DiscErrBadRequest)
	bad = map[string]any{"sort": "device_id", "limit": 2, "cursor": page1.NextCursor, "dir": "desc"}
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.list_devices", bad), DiscErrBadRequest)
	bad = map[string]any{"sort": "device_id", "cursor": "not-a-cursor!!"}
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.list_devices", bad), DiscErrBadRequest)

	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.list_devices", map[string]any{"transport": "usb"}), DiscErrBadRequest)
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.list_devices", map[string]any{"sort": "evil; DROP TABLE devices"}), DiscErrBadRequest)
}

func TestDiscoveryGetDevice(t *testing.T) {
	plat, d, _ := newIngestPlatform(t)
	markOnline(t, plat, d)
	if _, err := plat.DB.Exec(`UPDATE devices SET description='hall sensor' WHERE id=?`, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := plat.MergeReported(d, map[string]any{"features": []string{"Temp"}, "temp": 21.5, "nested": map[string]any{"a": 1}}); err != nil {
		t.Fatal(err)
	}
	if err := plat.SetDesired(d, map[string]any{"interval": 5}, false); err != nil {
		t.Fatal(err)
	}

	rep := discoveryCall(t, plat, 1, "default", "platform.get_device", map[string]any{"product_id": "home", "device_id": "dev1"})
	raw, _ := json.Marshal(rep.Result)
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !rep.OK || got["description"] != "hall sensor" || got["status"] != "online" {
		t.Fatalf("detail = %s", raw)
	}
	feats, _ := got["features"].([]any)
	if len(feats) != 1 || feats[0] != "temp" {
		t.Errorf("features = %v", got["features"])
	}
	reported, _ := got["reported"].(map[string]any)
	if reported["temp"] != 21.5 {
		t.Errorf("reported = %v", reported)
	}
	if nested, _ := reported["nested"].(map[string]any); nested["a"] != float64(1) {
		t.Errorf("nested reported = %v", reported["nested"])
	}
	desired, _ := got["desired"].(map[string]any)
	if desired["interval"] != float64(5) {
		t.Errorf("desired = %v", desired)
	}
	methods, _ := got["methods"].([]any)
	hasList := false
	for _, m := range methods {
		if mm, _ := m.(map[string]any); mm["name"] == "rpc-list" {
			hasList = true
		}
	}
	if !hasList {
		t.Errorf("methods missing rpc-list: %v", methods)
	}
	if conn, _ := got["connection"].(map[string]any); conn == nil || conn["topic_style"] != "short" {
		t.Errorf("connection = %v", got["connection"])
	}

	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.get_device", map[string]any{"product_id": "home", "device_id": "nope"}), DiscErrUnknownDevice)
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.get_device", map[string]any{"product_id": "home"}), DiscErrBadRequest)
	// Another account slug cannot read this device.
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "elsewhere", "platform.get_device", map[string]any{"product_id": "home", "device_id": "dev1"}), DiscErrUnknownDevice)
}

func TestDiscoveryListProducts(t *testing.T) {
	plat := newTestPlatform(t, config.Config{})
	if _, err := plat.CreateProduct(1, ProductInput{ProductID: "alpha", Name: "Alpha"}); err != nil {
		t.Fatal(err)
	}
	if _, err := plat.CreateProduct(1, ProductInput{ProductID: "beta", Name: "Beta"}); err != nil {
		t.Fatal(err)
	}
	page1 := discoveryResult[DiscoveryProductPage](t, discoveryCall(t, plat, 1, "default", "platform.list_products", map[string]any{"limit": 1}))
	if page1.Total != 2 || len(page1.Items) != 1 || !page1.HasMore || page1.NextCursor == "" {
		t.Fatalf("page1 = %+v", page1)
	}
	if page1.Items[0].ProductID != "alpha" || len(page1.Items[0].Methods) == 0 {
		t.Fatalf("page1 item = %+v", page1.Items[0])
	}
	page2 := discoveryResult[DiscoveryProductPage](t, discoveryCall(t, plat, 1, "default", "platform.list_products", map[string]any{"limit": 1, "cursor": page1.NextCursor}))
	if page2.Total != 2 || len(page2.Items) != 1 || page2.Items[0].ProductID != "beta" || page2.HasMore || page2.NextCursor != "" {
		t.Fatalf("page2 = %+v", page2)
	}
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.list_products", map[string]any{"cursor": "bogus"}), DiscErrBadRequest)
	// Unknown account sees nothing.
	empty := discoveryResult[DiscoveryProductPage](t, discoveryCall(t, plat, 9, "default", "platform.list_products", nil))
	if empty.Total != 0 || len(empty.Items) != 0 {
		t.Fatalf("empty = %+v", empty)
	}
}

func TestDiscoveryListMethodsSchemaAndValidation(t *testing.T) {
	plat, d, _ := newIngestPlatform(t)

	rep := discoveryCall(t, plat, 1, "default", "platform.list_methods", map[string]any{"product_id": "home", "source": "schema"})
	got := discoveryResult[DiscoveryMethodsResult](t, rep)
	if got.Source != "schema" || got.Degraded != "" || !strings.Contains(string(got.Methods), "rpc-list") {
		t.Fatalf("schema = %+v (%s)", got, got.Methods)
	}

	// auto without device_id falls back to the schema with a reason.
	got = discoveryResult[DiscoveryMethodsResult](t, discoveryCall(t, plat, 1, "default", "platform.list_methods", map[string]any{"product_id": "home"}))
	if got.Source != "schema" || got.Degraded != "no device_id" {
		t.Fatalf("auto no device = %+v", got)
	}
	// auto on an offline device also falls back.
	got = discoveryResult[DiscoveryMethodsResult](t, discoveryCall(t, plat, 1, "default", "platform.list_methods", map[string]any{"product_id": "home", "device_id": d.DeviceID}))
	if got.Source != "schema" || got.Degraded != "offline" {
		t.Fatalf("auto offline = %+v", got)
	}

	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.list_methods", map[string]any{"product_id": "ghost"}), DiscErrUnknownProduct)
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.list_methods", map[string]any{"product_id": "home", "source": "magic"}), DiscErrBadRequest)
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.list_methods", map[string]any{"product_id": "home", "source": "live"}), DiscErrBadRequest)
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.list_methods", map[string]any{"product_id": "home", "device_id": d.DeviceID, "source": "live"}), DiscErrOffline)
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.list_methods", map[string]any{"product_id": "home", "device_id": "nope", "source": "live"}), DiscErrUnknownDevice)
}

func TestDiscoveryListMethodsLiveAndCache(t *testing.T) {
	plat := newTestPlatform(t, config.Config{})
	pub := newFakePub()
	plat.SetPublisher(pub)
	if _, err := plat.CreateProduct(1, ProductInput{ProductID: "home", Name: "Home", TopicStyleDefault: "full"}); err != nil {
		t.Fatal(err)
	}
	d, _, err := plat.CreateDevice(1, DeviceInput{ProductID: "home", DeviceID: "dev1"})
	if err != nil {
		t.Fatal(err)
	}
	markOnline(t, plat, d)

	answerRPC := func(from int, data string) {
		_, body := awaitPubContaining(t, pub, from, `"method":"rpc-list"`)
		var req struct {
			ID uint32 `json:"id"`
		}
		if err := json.Unmarshal(body, &req); err != nil || req.ID == 0 {
			t.Fatalf("rpc downlink = %s", body)
		}
		if err := plat.CompleteRPC(d, []byte(fmt.Sprintf(`{"id":%d,"code":0,"message":"ok","data":%s}`, req.ID, data))); err != nil {
			t.Fatal(err)
		}
	}

	done := make(chan *DiscoveryReply, 1)
	go func() {
		raw, _ := json.Marshal(map[string]any{"product_id": "home", "device_id": "dev1", "source": "live"})
		done <- plat.HandleDiscovery(context.Background(), 1, "default", "bot", DiscoveryRequest{ID: "live-1", Method: "platform.list_methods", Params: raw})
	}()
	answerRPC(0, `[{"name":"reboot"},{"name":"set_led"}]`)
	rep := <-done
	got := discoveryResult[DiscoveryMethodsResult](t, rep)
	if got.Source != "live" || got.Cached || !strings.Contains(string(got.Methods), "set_led") {
		t.Fatalf("live = %+v (%s)", got, got.Methods)
	}

	// Second call within the TTL is served from the cache without a downlink.
	before := pubLen(pub)
	raw, _ := json.Marshal(map[string]any{"product_id": "home", "device_id": "dev1"})
	rep = plat.HandleDiscovery(context.Background(), 1, "default", "bot", DiscoveryRequest{ID: "live-2", Method: "platform.list_methods", Params: raw})
	got = discoveryResult[DiscoveryMethodsResult](t, rep)
	if got.Source != "live" || !got.Cached || got.CachedAt == 0 || !strings.Contains(string(got.Methods), "set_led") {
		t.Fatalf("cached = %+v", got)
	}
	if pubLen(pub) != before {
		t.Fatalf("cached call published a downlink")
	}

	// fresh=true bypasses the cache.
	done2 := make(chan *DiscoveryReply, 1)
	go func() {
		raw, _ := json.Marshal(map[string]any{"product_id": "home", "device_id": "dev1", "source": "live", "fresh": true})
		done2 <- plat.HandleDiscovery(context.Background(), 1, "default", "bot", DiscoveryRequest{ID: "live-3", Method: "platform.list_methods", Params: raw})
	}()
	answerRPC(before, `[{"name":"set_led"},{"name":"rpc-list"}]`)
	rep = <-done2
	got = discoveryResult[DiscoveryMethodsResult](t, rep)
	if got.Source != "live" || got.Cached || !strings.Contains(string(got.Methods), `"rpc-list"`) {
		t.Fatalf("fresh = %+v (%s)", got, got.Methods)
	}
}

func TestDiscoveryListMethodsTimeout(t *testing.T) {
	plat := newTestPlatform(t, config.Config{})
	pub := newFakePub()
	plat.SetPublisher(pub)
	if _, err := plat.CreateProduct(1, ProductInput{ProductID: "home", Name: "Home", TopicStyleDefault: "full"}); err != nil {
		t.Fatal(err)
	}
	d, _, err := plat.CreateDevice(1, DeviceInput{ProductID: "home", DeviceID: "dev1"})
	if err != nil {
		t.Fatal(err)
	}
	markOnline(t, plat, d)

	rep := discoveryCall(t, plat, 1, "default", "platform.list_methods", map[string]any{"product_id": "home", "device_id": "dev1", "source": "live", "timeout_ms": 20})
	expectDiscoveryErr(t, rep, DiscErrTimeout)
	rep = discoveryCall(t, plat, 1, "default", "platform.list_methods", map[string]any{"product_id": "home", "device_id": "dev1", "timeout_ms": 20})
	got := discoveryResult[DiscoveryMethodsResult](t, rep)
	if got.Source != "schema" || got.Degraded != "timeout" || !strings.Contains(string(got.Methods), "rpc-list") {
		t.Fatalf("auto timeout = %+v", got)
	}
}

func TestDiscoveryInvokeRPC(t *testing.T) {
	plat := newTestPlatform(t, config.Config{})
	pub := newFakePub()
	plat.SetPublisher(pub)
	if _, err := plat.CreateProduct(1, ProductInput{ProductID: "home", Name: "Home", TopicStyleDefault: "full"}); err != nil {
		t.Fatal(err)
	}
	d, _, err := plat.CreateDevice(1, DeviceInput{ProductID: "home", DeviceID: "dev1"})
	if err != nil {
		t.Fatal(err)
	}
	offline, _, err := plat.CreateDevice(1, DeviceInput{ProductID: "home", DeviceID: "dev2"})
	if err != nil {
		t.Fatal(err)
	}
	markOnline(t, plat, d)

	// wait=false accepts the call and returns immediately.
	rep := discoveryCall(t, plat, 1, "default", "platform.invoke_rpc", map[string]any{
		"product_id": "home", "device_id": "dev1", "method": "set_led", "params": map[string]any{"on": true}, "wait": false,
	})
	res := discoveryResult[DiscoveryRPCResult](t, rep)
	if !res.Accepted || res.Status != "pending" || res.RequestID == 0 {
		t.Fatalf("accepted = %+v", res)
	}
	var corr, status string
	if err := plat.DB.QueryRow(`SELECT correlation_id, status FROM rpc_calls WHERE device_pk=? AND request_id=?`, d.ID, res.RequestID).Scan(&corr, &status); err != nil {
		t.Fatal(err)
	}
	if corr != "extplg:bot" || status != "pending" {
		t.Errorf("rpc_calls row = %q %q", corr, status)
	}

	// wait=true blocks until the device answers.
	before := pubLen(pub)
	done := make(chan *DiscoveryReply, 1)
	go func() {
		raw, _ := json.Marshal(map[string]any{"product_id": "home", "device_id": "dev1", "method": "set_led", "params": map[string]any{"on": true}})
		done <- plat.HandleDiscovery(context.Background(), 1, "default", "bot", DiscoveryRequest{ID: "rpc-1", Method: "platform.invoke_rpc", Params: raw})
	}()
	_, body := awaitPubContaining(t, pub, before, `"method":"set_led"`)
	var down struct {
		ID     uint32         `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal(body, &down); err != nil || down.Method != "set_led" || down.Params["on"] != true {
		t.Fatalf("downlink = %s", body)
	}
	if err := plat.CompleteRPC(d, []byte(fmt.Sprintf(`{"id":%d,"code":0,"message":"ok","data":{"done":true}}`, down.ID))); err != nil {
		t.Fatal(err)
	}
	res = discoveryResult[DiscoveryRPCResult](t, <-done)
	if res.Status != "ok" || res.Code != 0 || !strings.Contains(string(res.Data), `"done":true`) {
		t.Fatalf("wait result = %+v (%s)", res, res.Data)
	}

	// wait=true on an offline device fails before touching the wire.
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.invoke_rpc", map[string]any{
		"product_id": "home", "device_id": offline.DeviceID, "method": "set_led",
	}), DiscErrOffline)
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.invoke_rpc", map[string]any{
		"product_id": "home", "device_id": "dev1",
	}), DiscErrBadRequest)
	expectDiscoveryErr(t, discoveryCall(t, plat, 1, "default", "platform.invoke_rpc", map[string]any{
		"product_id": "home", "device_id": "ghost", "method": "set_led",
	}), DiscErrUnknownDevice)
}

func TestDiscoveryListDevicesTrimsToBudgetWithoutGaps(t *testing.T) {
	plat := newTestPlatform(t, config.Config{})
	if _, err := plat.CreateProduct(1, ProductInput{ProductID: "home", Name: "Home"}); err != nil {
		t.Fatal(err)
	}
	const count = 40
	bigName := strings.Repeat("n", 3000)
	for i := 0; i < count; i++ {
		if _, _, err := plat.CreateDevice(1, DeviceInput{
			ProductID: "home",
			DeviceID:  fmt.Sprintf("dev-%02d", i),
			Name:      bigName,
		}); err != nil {
			t.Fatal(err)
		}
	}

	seen := map[string]bool{}
	params := map[string]any{"sort": "device_id", "limit": DiscoveryPageMax}
	pages := 0
	for {
		rep := discoveryCall(t, plat, 1, "default", "platform.list_devices", params)
		raw, _ := json.Marshal(rep)
		if len(raw) > DiscoveryPayloadBudget {
			t.Fatalf("reply size %d exceeds budget %d", len(raw), DiscoveryPayloadBudget)
		}
		page := discoveryResult[DiscoveryDevicePage](t, rep)
		pages++
		if len(page.Items) == 0 && page.HasMore {
			t.Fatalf("page %d empty but has_more", pages)
		}
		for _, it := range page.Items {
			if seen[it.DeviceID] {
				t.Fatalf("device %s returned twice across pages", it.DeviceID)
			}
			seen[it.DeviceID] = true
		}
		if !page.HasMore {
			break
		}
		if page.NextCursor == "" {
			t.Fatalf("page %d has_more without next_cursor", pages)
		}
		params = map[string]any{"sort": "device_id", "limit": DiscoveryPageMax, "cursor": page.NextCursor}
		if pages > count {
			t.Fatal("paging did not terminate")
		}
	}
	if len(seen) != count {
		t.Fatalf("collected %d devices, want %d", len(seen), count)
	}
	if pages < 2 {
		t.Fatalf("expected trimming to split %d large devices across pages, got %d", count, pages)
	}
}
