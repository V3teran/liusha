package tools

import (
	"testing"

	"github.com/V3teran/liusha/internal/sandbox"
)

func TestAvailability(t *testing.T) {
	inv := sandbox.Inventory{Tools: map[string]bool{"nmap": true, "sqlmap": false}}
	if CLIAvailability(inv, "nmap") != Available || CLIAvailability(inv, "sqlmap") != NotInstalled || CLIAvailability(inv, "unreported") != NotInstalled {
		t.Fatal("CLI 工具按沙盒上报判定，未上报视为未安装")
	}
	if FunctionAvailability(inv, true, BrowserDrive) != NotInstalled {
		t.Fatal("浏览器不可用时 browser_drive 不可用")
	}
	inv.Browser.Installed = true
	if FunctionAvailability(inv, true, BrowserDrive) != Available || FunctionAvailability(inv, false, "http_request") != Available {
		t.Fatal("浏览器可用时 browser_drive 可用；其余函数工具恒可用")
	}
	if FunctionAvailability(inv, false, WebSearch) != NotConnected || FunctionAvailability(inv, true, WebSearch) != Available {
		t.Fatal("web_search 取决于有没有接入搜索服务")
	}
	if FunctionAvailability(inv, false, "web_fetch") != Available {
		t.Fatal("web_fetch 不依赖搜索服务")
	}
}
