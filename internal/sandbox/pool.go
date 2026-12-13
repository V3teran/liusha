package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Pool 是沙盒池：名字 → 客户端（配置 sandboxes，共用 sandbox.token）。任务钉在其中一台上
// （task.Task.Sandbox），此后命令、浏览器、发往目标的流量与文件都只经那一台。
type Pool struct {
	clients map[string]*HTTPClient
}

// NewPool 按配置构造沙盒池。
func NewPool(urls map[string]string, token string) *Pool {
	p := &Pool{clients: make(map[string]*HTTPClient, len(urls))}
	for name, u := range urls {
		p.clients[name] = NewClient(u, token)
	}
	return p
}

// Names 返回池里的沙盒名（字典序）。
func (p *Pool) Names() []string {
	return slices.Sorted(maps.Keys(p.clients))
}

// ErrNotInPool 表示任务钉的沙盒已不在配置里：沙盒挂了或被移出不迁移任务（任务的进程、浏览器
// 登录态、文件都在那台上），以这个明确原因失败。
var ErrNotInPool = errors.New("任务所属的沙盒不在沙盒池配置里")

// Client 返回名为 name 的沙盒的客户端。
func (p *Pool) Client(name string) (*HTTPClient, error) {
	c, ok := p.clients[name]
	if !ok {
		return nil, fmt.Errorf("%w：%q（已配置 %v）", ErrNotInPool, name, p.Names())
	}
	return c, nil
}

// Files 返回名为 name 的沙盒的任务文件接口。
func (p *Pool) Files(name string) (Files, error) {
	c, err := p.Client(name)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// WorkspaceDir 返回名为 name 的沙盒的工作区根（交给 agent 的形式）：任务文件在命令里的绝对路径
// 是它加相对路径。
func (p *Pool) WorkspaceDir(ctx context.Context, name string) (string, error) {
	c, err := p.Client(name)
	if err != nil {
		return "", err
	}
	inv, err := c.Inventory(ctx)
	if err != nil {
		return "", fmt.Errorf("沙盒 %s: %w", name, err)
	}
	if inv.WorkspaceDir == "" {
		return "", fmt.Errorf("沙盒 %s 没有报告工作区根（协议版本 %d）", name, inv.ProtocolVersion)
	}
	return inv.WorkspaceDir, nil
}

// Probe 逐台盘点：可达各台的盘点（名字 → 结果）与读不到的各台（名字 → 原因）。健康检查用它说清
// 「几台可达、缺的是哪台」——把整个池压成一个 error 只能说「不可达」，运维看不出还剩几台能用。
// 与 Inventory 的分工：那个回答「任务能指望哪些能力」（有一台读不到就是未知，任务可能钉在它上面），
// 这个回答「此刻各台怎么样」。
func (p *Pool) Probe(ctx context.Context) (up map[string]Inventory, down map[string]error) {
	up = make(map[string]Inventory, len(p.clients))
	down = map[string]error{}
	for name, c := range p.clients {
		inv, err := c.Inventory(ctx)
		if err != nil {
			down[name] = err
			continue
		}
		up[name] = inv
	}
	return up, down
}

// Inventory 返回整个池的能力：一项能力只有每台沙盒都具备才算具备（任务可能钉在任何一台上）。
// 有一台读不到即返回错误——这时能力未知，不能报成具备。
func (p *Pool) Inventory(ctx context.Context) (Inventory, error) {
	all := make(map[string]Inventory, len(p.clients))
	for _, name := range p.Names() {
		inv, err := p.clients[name].Inventory(ctx)
		if err != nil {
			return Inventory{}, fmt.Errorf("沙盒 %s: %w", name, err)
		}
		all[name] = inv
	}
	return Merge(all), nil
}

// Merge 把几台的盘点合成一份公共能力：一项工具只有每台都装了才算有，浏览器每台都有才算有，
// 协议版本不一致按 0 报（错位不悄悄降级）。工具清单以各台的并集为全集——一台报了的工具，别的台上
// 没有时算不具备。缺东西时写明是哪台缺的（读不到就无从排查）。
func Merge(all map[string]Inventory) Inventory {
	var out Inventory
	missingBrowser := ""
	for i, name := range slices.Sorted(maps.Keys(all)) {
		inv := all[name]
		if i == 0 {
			out = Inventory{ProtocolVersion: inv.ProtocolVersion, Tools: maps.Clone(inv.Tools), Browser: inv.Browser}
			if !inv.Browser.Installed {
				missingBrowser = fmt.Sprintf("沙盒 %s：%s", name, inv.Browser.Detail)
			}
			continue
		}
		if inv.ProtocolVersion != out.ProtocolVersion {
			out.ProtocolVersion = 0
		}
		for tool := range inv.Tools {
			if _, ok := out.Tools[tool]; !ok {
				out.Tools[tool] = false
			}
		}
		for tool, ok := range out.Tools {
			out.Tools[tool] = ok && inv.Tools[tool]
		}
		if !inv.Browser.Installed && missingBrowser == "" {
			missingBrowser = fmt.Sprintf("沙盒 %s：%s", name, inv.Browser.Detail)
		}
	}
	if missingBrowser != "" {
		out.Browser = BrowserStatus{Detail: missingBrowser}
	}
	return out
}
