package tools

import "github.com/V3teran/liusha/internal/sandbox"

// BrowserDrive 是浏览器操作工具的名称：它在沙盒里驱动浏览器，可用性取决于沙盒的浏览器能力。
const BrowserDrive = "browser_drive"

// WebSearch 是网页检索工具的名称：可用性取决于有没有接入搜索服务。
const WebSearch = "web_search"

// Availability 是一个工具此刻能不能用；不能用时说明缺的是什么。
type Availability string

const (
	Available    Availability = "available"
	NotInstalled Availability = "not_installed" // 沙盒上没有装（CLI 工具），或沙盒没有浏览器（browser_drive）
	NotConnected Availability = "not_connected" // 没有接入搜索服务（web_search）
)

// CLIAvailability 判定 CLI 工具：沙盒上报已安装才可用（未上报的视为未安装）。
func CLIAvailability(inv sandbox.Inventory, name string) Availability {
	if inv.Tools[name] {
		return Available
	}
	return NotInstalled
}

// FunctionAvailability 判定函数工具：browser_drive 取决于沙盒的浏览器能力，web_search 取决于
// 有没有接入搜索服务，其余函数工具在 runner 进程内执行、恒可用。
func FunctionAvailability(inv sandbox.Inventory, searchConnected bool, name string) Availability {
	switch name {
	case BrowserDrive:
		if !inv.Browser.Installed {
			return NotInstalled
		}
	case WebSearch:
		if !searchConnected {
			return NotConnected
		}
	}
	return Available
}

// DependsOnSandbox 报告函数工具的可用性是否要看沙盒（沙盒不可达时它的可用性未知）。
func DependsOnSandbox(name string) bool { return name == BrowserDrive }
