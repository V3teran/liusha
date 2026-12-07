package tools

import (
	"testing"

	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/search"
)

func TestAvailability(t *testing.T) {
	all := func(search.Target) bool { return true }
	none := func(search.Target) bool { return false }
	webOnly := func(t search.Target) bool { return t == search.TargetWeb }

	inv := sandbox.Inventory{Tools: map[string]bool{"nmap": true, "sqlmap": false}}
	if CLIAvailability(inv, "nmap") != Available || CLIAvailability(inv, "sqlmap") != NotInstalled || CLIAvailability(inv, "unreported") != NotInstalled {
		t.Fatal("CLI 工具按沙盒上报判定，未上报视为未安装")
	}
	if FunctionAvailability(inv, all, BrowserDrive) != NotInstalled {
		t.Fatal("浏览器不可用时 browser_drive 不可用")
	}
	inv.Browser.Installed = true
	if FunctionAvailability(inv, all, BrowserDrive) != Available || FunctionAvailability(inv, none, "http_request") != Available {
		t.Fatal("浏览器可用时 browser_drive 可用；其余函数工具恒可用")
	}
	if FunctionAvailability(inv, none, WebSearch) != NotConnected || FunctionAvailability(inv, all, WebSearch) != Available {
		t.Fatal("web_search 取决于有没有接入网页检索的服务")
	}
	if FunctionAvailability(inv, webOnly, CodeSearch) != NotConnected || FunctionAvailability(inv, webOnly, WebSearch) != Available {
		t.Fatal("code_search 取决于有没有接入代码检索的服务，网页检索的不算")
	}
	if FunctionAvailability(inv, none, "web_fetch") != Available {
		t.Fatal("web_fetch 不依赖搜索服务")
	}
}
