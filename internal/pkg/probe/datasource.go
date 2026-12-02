// Package probe 对远程数据源做周期性 TCP 探活并维护内存快照。
package probe

import (
	"net"
	"sync"
	"time"
)

// Item 是单个数据源的探活结果。
type Item struct {
	Name      string    `json:"name"`
	Addr      string    `json:"addr"`
	Online    bool      `json:"online"`
	LatencyMs int64     `json:"latency_ms"`
	CheckedAt time.Time `json:"checked_at"`
	Error     string    `json:"error"`
}

const dialTimeout = 2 * time.Second

// Prober 周期性并发探测 Hive 与 Kafka。
type Prober struct {
	mu       sync.RWMutex
	items    map[string]Item
	interval time.Duration
	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// NewProber 构造探活器，interval 为探测周期。
func NewProber(hiveAddr, kafkaAddr string, interval time.Duration) *Prober {
	return &Prober{
		items: map[string]Item{
			"hive":  {Name: "hive", Addr: hiveAddr},
			"kafka": {Name: "kafka", Addr: kafkaAddr},
		},
		interval: interval,
		stop:     make(chan struct{}),
	}
}

// Start 立即执行首轮探测并启动后台周期任务。
func (p *Prober) Start() {
	p.checkAll()
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		ticker := time.NewTicker(p.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				p.checkAll()
			case <-p.stop:
				return
			}
		}
	}()
}

// Stop 停止后台探测并等待退出。
func (p *Prober) Stop() {
	p.stopOnce.Do(func() { close(p.stop) })
	p.wg.Wait()
}

// Snapshot 返回稳定顺序的探活快照。
func (p *Prober) Snapshot() []Item {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return []Item{p.items["hive"], p.items["kafka"]}
}

func (p *Prober) checkAll() {
	var wg sync.WaitGroup
	for _, key := range []string{"hive", "kafka"} {
		wg.Add(1)
		go func(k string) {
			defer wg.Done()
			p.checkOne(k)
		}(key)
	}
	wg.Wait()
}

func (p *Prober) checkOne(key string) {
	p.mu.RLock()
	addr := p.items[key].Addr
	p.mu.RUnlock()

	start := time.Now()
	conn, err := net.DialTimeout("tcp", addr, dialTimeout)
	latency := time.Since(start).Milliseconds()
	checkedAt := time.Now()
	online := err == nil
	errText := ""
	if err != nil {
		errText = err.Error()
	} else {
		_ = conn.Close()
	}

	p.mu.Lock()
	item := p.items[key]
	item.Online = online
	item.LatencyMs = latency
	item.CheckedAt = checkedAt
	item.Error = errText
	p.items[key] = item
	p.mu.Unlock()
}
