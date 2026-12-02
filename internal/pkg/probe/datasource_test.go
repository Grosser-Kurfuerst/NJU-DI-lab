package probe

import (
	"encoding/json"
	"net"
	"testing"
	"time"
)

func TestProberReflectsListenerState(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hiveAddr := listener.Addr().String()
	kafkaAddr := "127.0.0.1:1"

	p := NewProber(hiveAddr, kafkaAddr, 50*time.Millisecond)
	p.Start()
	defer p.Stop()

	if !waitFor(t, p, "hive", true) {
		t.Fatal("Hive 监听打开时应探测为在线")
	}
	if !waitFor(t, p, "kafka", false) {
		t.Fatal("Kafka 端口关闭时应探测为离线")
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if !waitFor(t, p, "hive", false) {
		t.Fatal("Hive 监听关闭后应探测为离线")
	}

	snapshot := p.Snapshot()
	if len(snapshot) != 2 || snapshot[0].Name != "hive" || snapshot[1].Name != "kafka" {
		t.Fatalf("快照顺序应稳定为 hive/kafka: %+v", snapshot)
	}
	if snapshot[0].Addr != hiveAddr || snapshot[1].Addr != kafkaAddr {
		t.Fatalf("快照地址不正确: %+v", snapshot)
	}
}

func waitFor(t *testing.T, p *Prober, name string, want bool) bool {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, item := range p.Snapshot() {
			if item.Name == name && item.Online == want {
				return true
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func TestItemJSONShape(t *testing.T) {
	item := Item{Name: "hive", Addr: "127.0.0.1:1", Online: true, LatencyMs: 3, CheckedAt: time.Now(), Error: ""}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"name", "addr", "online", "latency_ms", "checked_at", "error"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("Item JSON 缺少字段 %q: %s", key, raw)
		}
	}
	if decoded["name"] != "hive" || decoded["online"] != true || decoded["latency_ms"] != float64(3) {
		t.Fatalf("Item JSON 字段值不正确: %s", raw)
	}
}
