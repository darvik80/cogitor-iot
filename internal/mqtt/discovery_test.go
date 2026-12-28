package mqtt

import (
	"bytes"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mochi-mqtt/server/v2/packets"

	"cogitor-iot/internal/protocol"
	"cogitor-iot/internal/services"
)

type discReplyMsg struct {
	topic   string
	payload []byte
}

// discoveryBroker returns an isolation broker with the rules bus enabled and
// replies captured through the discPublish seam instead of a live mochi server.
func discoveryBroker(t *testing.T) (*Broker, chan discReplyMsg) {
	t.Helper()
	b, _, _, _ := newIsolationBroker(t)
	b.cfg.Rules.Enabled = true
	ch := make(chan discReplyMsg, 64)
	var mu sync.Mutex
	b.discPublish = func(topic string, payload []byte) error {
		mu.Lock()
		defer mu.Unlock()
		ch <- discReplyMsg{topic: topic, payload: append([]byte(nil), payload...)}
		return nil
	}
	return b, ch
}

func sendDiscovery(b *Broker, user, slug, target, kind, payload string) {
	b.handleCommand(protocol.RulesCommandsRootForAccount(b.cfg.Rules.Prefix, slug)+protocol.PseudoPlatform+"/"+target+"/"+kind, []byte(payload), user)
}

func expectReply(t *testing.T, ch chan discReplyMsg) (discReplyMsg, services.DiscoveryReply) {
	t.Helper()
	select {
	case m := <-ch:
		var rep services.DiscoveryReply
		if err := json.Unmarshal(m.payload, &rep); err != nil {
			t.Fatalf("reply decode: %v (%s)", err, m.payload)
		}
		return m, rep
	case <-time.After(2 * time.Second):
		t.Fatal("no discovery reply")
	}
	return discReplyMsg{}, services.DiscoveryReply{}
}

func expectNoReply(t *testing.T, ch chan discReplyMsg) {
	t.Helper()
	select {
	case m := <-ch:
		t.Fatalf("unexpected reply on %s: %s", m.topic, m.payload)
	case <-time.After(120 * time.Millisecond):
	}
}

func TestDiscoveryBrokerHelloAndScoping(t *testing.T) {
	b, replies := discoveryBroker(t)
	cmd := protocol.RulesDiscoveryCommandFor("platform/v1", "alice", "_self")
	sendDiscovery(b, "extplg_alice_bot", "alice", "_self", protocol.CmdDiscovery, `{"id":"h1","method":"platform.hello"}`)
	m, rep := expectReply(t, replies)
	if m.topic != "platform/v1/events/alice/_platform/bot/discovery/reply" {
		t.Fatalf("reply topic = %q (%s)", m.topic, cmd)
	}
	if !rep.OK || rep.ID != "h1" || rep.Method != "platform.hello" {
		t.Fatalf("hello reply = %+v", rep)
	}
	raw, _ := json.Marshal(rep.Result)
	var hello map[string]any
	if err := json.Unmarshal(raw, &hello); err != nil {
		t.Fatal(err)
	}
	bus, _ := hello["bus"].(map[string]any)
	if bus["command_topic"] != "platform/v1/commands/alice/_platform/bot/discovery" {
		t.Errorf("command_topic = %v", bus["command_topic"])
	}
	if bus["reply_topic"] != "platform/v1/events/alice/_platform/bot/discovery/reply" {
		t.Errorf("reply_topic = %v", bus["reply_topic"])
	}

	// The explicit plugin id target works too, and the account comes from the
	// MQTT username: alice's plugin sees only alice's devices.
	sendDiscovery(b, "extplg_alice_bot", "alice", "bot", protocol.CmdDiscovery, `{"id":"d1","method":"platform.list_devices"}`)
	_, rep = expectReply(t, replies)
	if !rep.OK {
		t.Fatalf("list_devices = %+v", rep)
	}
	raw, _ = json.Marshal(rep.Result)
	var page services.DiscoveryDevicePage
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ProductID != "lamp" || page.Items[0].DeviceID != "l1" {
		t.Fatalf("alice list_devices = %+v", page)
	}

	// bob's plugin cannot read alice's device even by asking for its ids.
	sendDiscovery(b, "extplg_bob_bot", "bob", "_self", protocol.CmdDiscovery, `{"id":"g1","method":"platform.get_device","params":{"product_id":"lamp","device_id":"l1"}}`)
	_, rep = expectReply(t, replies)
	if rep.OK || rep.Error == nil || rep.Error.Code != services.DiscErrUnknownDevice {
		t.Fatalf("cross-account get_device = %+v", rep)
	}
}

func TestDiscoveryBrokerUnknownMethodAndKind(t *testing.T) {
	b, replies := discoveryBroker(t)
	sendDiscovery(b, "extplg_alice_bot", "alice", "_self", protocol.CmdDiscovery, `{"id":"u1","method":"platform.nope"}`)
	_, rep := expectReply(t, replies)
	if rep.OK || rep.Error == nil || rep.Error.Code != services.DiscErrUnknownMethod || rep.ID != "u1" {
		t.Fatalf("unknown method = %+v", rep)
	}

	sendDiscovery(b, "extplg_alice_bot", "alice", "_self", "evil", `{"id":"k1","method":"platform.hello"}`)
	_, rep = expectReply(t, replies)
	if rep.OK || rep.Error == nil || rep.Error.Code != services.DiscErrBadRequest || rep.ID != "k1" {
		t.Fatalf("unknown kind = %+v", rep)
	}

	sendDiscovery(b, "extplg_alice_bot", "alice", "_self", protocol.CmdDiscovery, `{"id":"m1"}`)
	_, rep = expectReply(t, replies)
	if rep.OK || rep.Error == nil || rep.Error.Code != services.DiscErrBadRequest || rep.ID != "m1" {
		t.Fatalf("missing method = %+v", rep)
	}
}

func TestDiscoveryBrokerDropsBadEnvelopesAndForeignTargets(t *testing.T) {
	b, replies := discoveryBroker(t)
	sendDiscovery(b, "extplg_alice_bot", "alice", "_self", protocol.CmdDiscovery, `not json`)
	sendDiscovery(b, "extplg_alice_bot", "alice", "_self", protocol.CmdDiscovery, `{"method":"platform.hello"}`)
	sendDiscovery(b, "extplg_alice_bot", "alice", "_self", protocol.CmdDiscovery, `{"id":"bad id","method":"platform.hello"}`)
	sendDiscovery(b, "extplg_alice_bot", "alice", "otherbot", protocol.CmdDiscovery, `{"id":"t1","method":"platform.hello"}`)
	expectNoReply(t, replies)
}

func TestDiscoveryBrokerRulesDisabled(t *testing.T) {
	b, _, _, _ := newIsolationBroker(t) // rules bus disabled by default
	replies := make(chan discReplyMsg, 4)
	b.discPublish = func(topic string, payload []byte) error {
		replies <- discReplyMsg{topic: topic, payload: append([]byte(nil), payload...)}
		return nil
	}
	sendDiscovery(b, "extplg_alice_bot", "alice", "_self", protocol.CmdDiscovery, `{"id":"r1","method":"platform.hello"}`)
	expectNoReply(t, replies)
}

func TestDiscoveryBrokerRateLimited(t *testing.T) {
	b, replies := discoveryBroker(t)
	const n = 25 // burst is 20, refill is 10/s
	for i := 0; i < n; i++ {
		sendDiscovery(b, "extplg_alice_bot", "alice", "_self", protocol.CmdDiscovery, `{"id":"r","method":"platform.hello"}`)
	}
	ok, limited := 0, 0
	for i := 0; i < n; i++ {
		_, rep := expectReply(t, replies)
		if rep.OK {
			ok++
			continue
		}
		if rep.Error == nil || rep.Error.Code != services.DiscErrRateLimited {
			t.Fatalf("unexpected error reply = %+v", rep)
		}
		limited++
	}
	if ok != discoveryRateBurst || limited != n-discoveryRateBurst {
		t.Fatalf("ok=%d limited=%d, want %d/%d", ok, limited, discoveryRateBurst, n-discoveryRateBurst)
	}
}

func TestDiscoveryBrokerQueueFull(t *testing.T) {
	b, replies := discoveryBroker(t)
	// Keep the lazy worker pool from starting so a full queue stays full.
	b.discOnce.Do(func() {})
	for i := 0; i < discoveryQueueSize; i++ {
		b.discCh <- discoveryJob{}
	}
	sendDiscovery(b, "extplg_alice_bot", "alice", "_self", protocol.CmdDiscovery, `{"id":"q1","method":"platform.hello"}`)
	_, rep := expectReply(t, replies)
	if rep.OK || rep.Error == nil || rep.Error.Code != services.DiscErrOverloaded || rep.ID != "q1" {
		t.Fatalf("overload reply = %+v", rep)
	}
}

func TestDiscoveryTopicACL(t *testing.T) {
	b, _, _, _ := newIsolationBroker(t)
	cfg := b.cfg
	h := &platHook{b: &Broker{cfg: cfg}}
	cases := []struct {
		user, topic string
		write, ok   bool
	}{
		{"extplg_alice_bot", "platform/v1/commands/alice/_platform/_self/discovery", true, true},
		{"extplg_alice_bot", "platform/v1/commands/alice/_platform/bot/discovery", true, true},
		{"extplg_alice_bot", "platform/v1/commands/bob/_platform/_self/discovery", true, false},
		{"extplg_alice_bot", "platform/v1/events/alice/_platform/bot/discovery/reply", false, true},
		{"extplg_alice_bot", "platform/v1/events/bob/_platform/bot/discovery/reply", false, false},
		{"extplg_alice_bot", "platform/v1/events/alice/_platform/bot/discovery/reply", true, false},
	}
	for _, c := range cases {
		if got := h.aclOK(c.user, c.topic, c.write); got != c.ok {
			t.Errorf("aclOK(%q, %q, write=%v)=%v want %v", c.user, c.topic, c.write, got, c.ok)
		}
	}
}

func TestPluginRateLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newPluginRateLimiter(10, 2)
	l.now = func() time.Time { return now }
	if !l.allow("a") || !l.allow("a") {
		t.Fatal("burst of 2 should pass")
	}
	if l.allow("a") {
		t.Fatal("third immediate call must be limited")
	}
	if !l.allow("b") {
		t.Fatal("buckets must be per key")
	}
	now = now.Add(150 * time.Millisecond) // 1.5 tokens refilled
	if !l.allow("a") {
		t.Fatal("refilled token should pass")
	}
	if l.allow("a") {
		t.Fatal("half token must not pass")
	}
	// Malformed or empty user keys never reach the limiter, but keep the map bounded.
	for i := 0; i < 1100; i++ {
		now = now.Add(time.Second)
		l.allow(string(rune('k')) + string(rune('a'+i%26)) + time.Duration(i).String())
	}
	l.mu.Lock()
	n := len(l.buckets)
	l.mu.Unlock()
	if n > 1024 {
		t.Fatalf("bucket map grew to %d", n)
	}
}

// TestWireExternalPluginDiscovery drives a real MQTT connection end to end:
// an external plugin registers, subscribes to its own events subtree, publishes
// a discovery envelope to the _platform pseudo-product, and receives the reply
// at QoS 1 on the derived reply topic.
func TestWireExternalPluginDiscovery(t *testing.T) {
	b, plat, alice, _ := newIsolationBroker(t)
	b.cfg.Rules.Enabled = true
	b.cfg.MQTT.Addr = "127.0.0.1:0"
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	defer time.Sleep(300 * time.Millisecond)
	defer b.Close()

	_, pass, err := plat.ExternalPlugins.Register(services.RegisterExternalPluginInput{
		ID: "bot", AccountID: alice.AccountID, AccountSlug: "alice", Name: "Bot",
	})
	if err != nil {
		t.Fatal(err)
	}

	conn, err := net.Dial("tcp", b.listenAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	writePacket := func(pk packets.Packet) {
		t.Helper()
		pk.ProtocolVersion = 5
		var buf bytes.Buffer
		var err error
		switch pk.FixedHeader.Type {
		case packets.Connect:
			err = pk.ConnectEncode(&buf)
		case packets.Subscribe:
			err = pk.SubscribeEncode(&buf)
		case packets.Publish:
			err = pk.PublishEncode(&buf)
		default:
			t.Fatalf("unsupported packet type %d", pk.FixedHeader.Type)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(buf.Bytes()); err != nil {
			t.Fatal(err)
		}
	}

	writePacket(packets.Packet{
		FixedHeader: packets.FixedHeader{Type: packets.Connect},
		Connect: packets.ConnectParams{
			ProtocolName:     []byte("MQTT"),
			ClientIdentifier: "extplg-wire",
			Clean:            true,
			Keepalive:        60,
			Username:         []byte("extplg_alice_bot"),
			Password:         []byte(pass),
			UsernameFlag:     true,
			PasswordFlag:     true,
		},
	})
	kind, body, err := readPacket(conn)
	if err != nil {
		t.Fatalf("no CONNACK: %v", err)
	}
	if kind != byte(packets.Connack) {
		t.Fatalf("first packet type %d, want connack", kind)
	}
	ack := packets.Packet{FixedHeader: packets.FixedHeader{Type: packets.Connack}, ProtocolVersion: 5}
	if err := ack.ConnackDecode(body); err != nil {
		t.Fatal(err)
	}
	if ack.ReasonCode != 0 {
		t.Fatalf("connect refused with 0x%02x", ack.ReasonCode)
	}

	writePacket(packets.Packet{
		FixedHeader: packets.FixedHeader{Type: packets.Subscribe, Qos: 1},
		PacketID:    1,
		Filters:     packets.Subscriptions{{Filter: "platform/v1/events/alice/#", Qos: 1}},
	})
	kind, _, err = readPacket(conn)
	if err != nil {
		t.Fatalf("no SUBACK: %v", err)
	}
	if kind != byte(packets.Suback) {
		t.Fatalf("packet type %d, want suback", kind)
	}

	cmdTopic := protocol.RulesDiscoveryCommandFor("platform/v1", "alice", "_self")
	writePacket(packets.Packet{
		FixedHeader: packets.FixedHeader{Type: packets.Publish},
		TopicName:   cmdTopic,
		Payload:     []byte(`{"id":"w1","method":"platform.list_devices"}`),
	})

	kind, body, err = readPacket(conn)
	if err != nil {
		t.Fatalf("no discovery reply: %v", err)
	}
	if kind != byte(packets.Publish) {
		t.Fatalf("packet type %d, want publish", kind)
	}
	// Decode as QoS 1: if the broker had downgraded the reply to QoS 0, the two
	// bytes it treats as PacketID would be eaten from the JSON payload.
	pub := packets.Packet{FixedHeader: packets.FixedHeader{Type: packets.Publish, Qos: 1}, ProtocolVersion: 5}
	if err := pub.PublishDecode(body); err != nil {
		t.Fatal(err)
	}
	if pub.TopicName != "platform/v1/events/alice/_platform/bot/discovery/reply" {
		t.Fatalf("reply topic = %q", pub.TopicName)
	}
	var rep services.DiscoveryReply
	if err := json.Unmarshal(pub.Payload, &rep); err != nil {
		t.Fatalf("reply decode: %v (%s)", err, pub.Payload)
	}
	if !rep.OK || rep.ID != "w1" || rep.Method != "platform.list_devices" {
		t.Fatalf("reply = %+v", rep)
	}
	raw, _ := json.Marshal(rep.Result)
	if !strings.Contains(string(raw), `"device_id":"l1"`) || strings.Contains(string(raw), `"h1"`) {
		t.Fatalf("reply result = %s", raw)
	}
}
