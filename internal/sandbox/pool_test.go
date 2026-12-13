package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 沙盒池：名字 → 客户端。任务钉在其中一台上，池只负责按名字取；名字不在池里要报出明确的原因
// （沙盒挂了、或从配置里移走了），不悄悄换一台——任务的文件、进程、登录态都在原来那台上。

func TestPool_NamesSorted(t *testing.T) {
	p := NewPool(map[string]string{"zulu": "http://z", "alpha": "http://a", "mike": "http://m"}, "")
	got := p.Names()
	want := []string{"alpha", "mike", "zulu"}
	if len(got) != len(want) {
		t.Fatalf("Names = %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Names = %v，期望按字典序 %v", got, want)
		}
	}
}

func TestPool_UnknownName(t *testing.T) {
	p := NewPool(map[string]string{"main": "http://a"}, "")
	if _, err := p.Client("ghost"); !errors.Is(err, ErrNotInPool) {
		t.Fatalf("不在池里的名字应报 ErrNotInPool，得 %v", err)
	}
	if _, err := p.Files("ghost"); !errors.Is(err, ErrNotInPool) {
		t.Fatalf("Files 同样报 ErrNotInPool，得 %v", err)
	}
	if _, err := p.WorkspaceDir(context.Background(), "ghost"); !errors.Is(err, ErrNotInPool) {
		t.Fatalf("WorkspaceDir 同样报 ErrNotInPool，得 %v", err)
	}
}

// 一台沙盒替身：按给定盘点响应回话。
func inventoryServer(t *testing.T, inv Inventory) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(inv); err != nil {
			t.Errorf("编码响应: %v", err)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// 池的能力是各台的公共部分：一项能力只有每台都具备才算具备（任务可能钉在任何一台上）。
func TestPool_InventoryIsIntersection(t *testing.T) {
	a := inventoryServer(t, Inventory{
		ProtocolVersion: ProtocolVersion,
		Tools:           map[string]bool{"nmap": true, "sqlmap": true},
		Browser:         BrowserStatus{Installed: true},
	})
	b := inventoryServer(t, Inventory{
		ProtocolVersion: ProtocolVersion,
		Tools:           map[string]bool{"nmap": true, "sqlmap": false},
		Browser:         BrowserStatus{Installed: true},
	})
	p := NewPool(map[string]string{"a": a.URL, "b": b.URL}, "")
	got, err := p.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !got.Tools["nmap"] {
		t.Error("两台都装了的工具应可用")
	}
	if got.Tools["sqlmap"] {
		t.Error("只有一台装了的工具不算可用（任务可能落在那台上）")
	}
	if !got.Browser.Installed {
		t.Error("浏览器两台都有即可用")
	}
	if got.ProtocolVersion != ProtocolVersion {
		t.Errorf("版本一致应照报，得 %d", got.ProtocolVersion)
	}
}

// 有一台的版本不同：按不一致报告（协议错位不悄悄降级，runner 据此让任务以「需重建镜像」结束）。
func TestPool_InventoryVersionMismatch(t *testing.T) {
	a := inventoryServer(t, Inventory{ProtocolVersion: ProtocolVersion, Tools: map[string]bool{}})
	b := inventoryServer(t, Inventory{ProtocolVersion: ProtocolVersion - 1, Tools: map[string]bool{}})
	p := NewPool(map[string]string{"a": a.URL, "b": b.URL}, "")
	got, err := p.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.ProtocolVersion != 0 {
		t.Fatalf("版本不一致时应报 0，得 %d", got.ProtocolVersion)
	}
}

// 有一台的浏览器缺了：池的浏览器能力不可用，并写明是哪台（运维据此去补）。
func TestPool_InventoryBrowserMissingOnOne(t *testing.T) {
	a := inventoryServer(t, Inventory{ProtocolVersion: ProtocolVersion, Tools: map[string]bool{}, Browser: BrowserStatus{Installed: true}})
	b := inventoryServer(t, Inventory{ProtocolVersion: ProtocolVersion, Tools: map[string]bool{}, Browser: BrowserStatus{Detail: "未安装 chromium"}})
	p := NewPool(map[string]string{"a": a.URL, "b": b.URL}, "")
	got, err := p.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Browser.Installed {
		t.Fatal("有一台没有浏览器，池的浏览器能力不算具备")
	}
	if got.Browser.Detail == "" {
		t.Error("应写明是哪台缺了什么（读不到就无从排查）")
	}
}

// 有一台读不到：整份能力未知，返回错误——不能把「读不到」报成「具备」。
func TestPool_InventoryUnreachable(t *testing.T) {
	ok := inventoryServer(t, Inventory{ProtocolVersion: ProtocolVersion, Tools: map[string]bool{"nmap": true}})
	p := NewPool(map[string]string{"ok": ok.URL, "dead": "http://127.0.0.1:1"}, "")
	if _, err := p.Inventory(context.Background()); err == nil {
		t.Fatal("有一台读不到应报错")
	}
}

// 工作区根取自沙盒自己的报告（交给 agent 的绝对路径以它为准）；沙盒没报告（旧协议）时报错，
// 不拿本地推测的路径顶上。
func TestPool_WorkspaceDir(t *testing.T) {
	with := inventoryServer(t, Inventory{ProtocolVersion: ProtocolVersion, WorkspaceDir: "/home/liusha/workspace"})
	p := NewPool(map[string]string{"a": with.URL}, "")
	got, err := p.WorkspaceDir(context.Background(), "a")
	if err != nil || got != "/home/liusha/workspace" {
		t.Fatalf("WorkspaceDir = %q, %v", got, err)
	}

	without := inventoryServer(t, Inventory{ProtocolVersion: ProtocolVersion})
	p = NewPool(map[string]string{"a": without.URL}, "")
	if _, err := p.WorkspaceDir(context.Background(), "a"); err == nil {
		t.Fatal("沙盒没报告工作区根应报错")
	}
}

// 池里的每台各是独立的客户端：地址末尾的斜杠不影响请求路径。
func TestPool_ClientPerSandbox(t *testing.T) {
	p := NewPool(map[string]string{"a": "http://127.0.0.1:1/", "b": "http://127.0.0.1:2"}, "")
	a, err := p.Client("a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Client("b")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("不同名字应是不同的客户端")
	}
	if a.baseURL != "http://127.0.0.1:1" || b.baseURL != "http://127.0.0.1:2" {
		t.Fatalf("地址不符: %q %q", a.baseURL, b.baseURL)
	}
}
