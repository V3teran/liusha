package proxy

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/filter"
)

// testWait 只作为失败的兜底：同步一律靠通道，等不到才说明行为不对。
const testWait = 10 * time.Second

// fakePublisher 在内存中收快照，避免单测起 Redis；每发布一条也送进 published，供测试按通道等待。
type fakePublisher struct {
	mu        sync.Mutex
	snapshots []*TrafficSnapshot
	failOn    error
	published chan *TrafficSnapshot
}

func newFakePublisher() *fakePublisher {
	return &fakePublisher{published: make(chan *TrafficSnapshot, 64)}
}

func (p *fakePublisher) Publish(_ context.Context, snap *TrafficSnapshot) error {
	if p.failOn != nil {
		return p.failOn
	}
	p.mu.Lock()
	p.snapshots = append(p.snapshots, snap)
	p.mu.Unlock()
	select {
	case p.published <- snap:
	default:
	}
	return nil
}

func (p *fakePublisher) Snapshots() []*TrafficSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*TrafficSnapshot(nil), p.snapshots...)
}

// next 等下一条发布的快照。
func (p *fakePublisher) next(t *testing.T) *TrafficSnapshot {
	t.Helper()
	select {
	case snap := <-p.published:
		return snap
	case <-time.After(testWait):
		t.Fatal("等不到快照发布")
		return nil
	}
}

// 默认放行全部的 cfg；上限设大避免误截断。
func defaultCfg() config.ProxyConfig {
	return config.ProxyConfig{
		MaxRequestBodyBytes:  1 << 20,
		MaxResponseBodyBytes: 1 << 20,
	}
}

// startProxy 在回环的空闲端口上服务代理，返回它与监听地址；测试结束时停止。
func startProxy(t *testing.T, cfg config.ProxyConfig, pub SnapshotPublisher) (*Server, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(ServerDeps{
		Filter: filter.NewTrafficFilter(cfg), Publisher: pub, Cfg: cfg,
		ListenAddr: ln.Addr().String(), CertDir: t.TempDir(), Source: "external", Logger: zerolog.Nop(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background()) //nolint:usetesting // Serve 要活到 Cleanup 里优雅停机，t.Context() 那时已经取消
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		srv.Stop()
		cancel()
		if err := <-served; err != nil {
			t.Errorf("Stop 之后 Serve 应正常返回，得 %v", err)
		}
	})
	return srv, ln.Addr().String()
}
