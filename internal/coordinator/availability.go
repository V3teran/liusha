package coordinator

import (
	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/allowlist"
	"github.com/V3teran/liusha/internal/registry"
)

// restrictToAvailable 把 agent 的工具名单收窄为「允许 ∩ 可用」：「全部」（*）先按工具全集展开，
// 再按装配方注入的可用性判定剔除当前环境用不了的工具（沙盒没装、外部服务没接入……）。名单为
// nil（拒绝）保持 nil；未注入判定时默认全部可用。被剔除的工具记日志，便于排查「已允许却没用上」。
func (d *Deps) restrictToAvailable(cfg agent.Agent) agent.Agent {
	var fnAll, cliAll []string
	for _, meta := range registry.FunctionToolCatalog {
		fnAll = append(fnAll, meta.Name)
	}
	if d.ToolsManifest != nil {
		cliAll = d.ToolsManifest.Names()
	}
	var dropped []string
	keep := func(allowed, all []string, available func(string) bool) []string {
		if allowed == nil {
			return nil
		}
		out := []string{}
		for _, name := range all {
			if !allowlist.Allows(allowed, name) {
				continue
			}
			if available != nil && !available(name) {
				dropped = append(dropped, name)
				continue
			}
			out = append(out, name)
		}
		return out
	}
	cfg.FunctionTools = keep(cfg.FunctionTools, fnAll, d.FunctionAvailable)
	cfg.CliTools = keep(cfg.CliTools, cliAll, d.CLIAvailable)
	if len(dropped) > 0 {
		d.Logger.Info().Str("agent", cfg.Code).Strs("tools", dropped).Msg("当前环境不可用，本轮用不上的已允许工具")
	}
	return cfg
}
