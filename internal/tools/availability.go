package tools

import (
	"github.com/V3teran/liusha/internal/httpreplay"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/search"
)

// BrowserDrive 是浏览器操作工具的名称：它在沙盒里驱动浏览器，可用性取决于沙盒的浏览器能力。
const BrowserDrive = "browser_drive"

// WebSearch 是网页检索工具的名称：可用性取决于有没有接入网页检索的服务。
const WebSearch = "web_search"

// SearchTarget 报告检索工具检索的对象：web_search 检索网页、code_search 检索代码；不是检索工具
// ok=false。它们的可用性取决于有没有接入检索这种对象的服务。
func SearchTarget(name string) (search.Target, bool) {
	switch name {
	case WebSearch:
		return search.TargetWeb, true
	case CodeSearch:
		return search.TargetCode, true
	}
	return "", false
}

// Availability 是一个工具此刻能不能用；不能用时说明缺的是什么。
type Availability string

const (
	Available    Availability = "available"
	NotInstalled Availability = "not_installed" // 沙盒上没有装（CLI 工具），或沙盒没有浏览器（browser_drive）
	NotConnected Availability = "not_connected" // 没有接入检索这种对象的服务（web_search / code_search）
)

// CLIAvailability 判定 CLI 工具：沙盒上报已安装才可用（未上报的视为未安装）。
func CLIAvailability(inv sandbox.Inventory, name string) Availability {
	if inv.Tools[name] {
		return Available
	}
	return NotInstalled
}

// FunctionAvailability 判定函数工具：browser_drive 取决于沙盒的浏览器能力，检索工具取决于有没有
// 接入检索对应对象的服务（connected），其余函数工具恒可用（http_request 的连接经沙盒出去，沙盒
// 可达即可用，见 DependsOnSandbox）。
func FunctionAvailability(inv sandbox.Inventory, connected func(search.Target) bool, name string) Availability {
	if name == BrowserDrive && !inv.Browser.Installed {
		return NotInstalled
	}
	if t, ok := SearchTarget(name); ok && !connected(t) {
		return NotConnected
	}
	return Available
}

// DependsOnSandbox 报告函数工具的可用性是否要看沙盒（沙盒不可达时它的可用性未知）：浏览器在沙盒里，
// 发请求的工具的连接从沙盒出去。
func DependsOnSandbox(name string) bool {
	return name == BrowserDrive || name == httpreplay.RequestTool
}
