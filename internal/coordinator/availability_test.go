package coordinator

import (
	"slices"
	"testing"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/tools/manifest"
)

func TestRestrictToAvailable(t *testing.T) {
	browserOK := false
	cliMap := map[string]bool{"tool_a": true, "tool_b": false, "tool_c": true}
	d := &Deps{
		Logger: zerolog.Nop(),
		ToolsManifest: &manifest.ToolManifest{Tools: []manifest.Tool{
			{Name: "tool_a"}, {Name: "tool_b"}, {Name: "tool_c"},
		}},
		FunctionAvailable: func(name string) bool {
			if name == "browser_drive" {
				return browserOK
			}
			return true
		},
		CLIAvailable: func(name string) bool { return cliMap[name] },
	}

	// 「全部」展开为工具全集再剔除不可用的；不可用的函数工具出局，其余保留。
	got := d.restrictToAvailable(agent.Agent{Config: agent.Config{FunctionTools: []string{"*"}, CliTools: []string{"*"}}})
	if slices.Contains(got.FunctionTools, "browser_drive") || !slices.Contains(got.FunctionTools, "command_run") {
		t.Fatalf("函数工具 = %v", got.FunctionTools)
	}
	if !slices.Equal(got.CliTools, []string{"tool_a", "tool_c"}) {
		t.Fatalf("CLI 工具 = %v", got.CliTools)
	}

	// 显式名单：只保留允许且可用的；拒绝（nil）保持拒绝，空集保持空集。
	got = d.restrictToAvailable(agent.Agent{Config: agent.Config{FunctionTools: nil, CliTools: []string{"tool_b", "tool_c"}}})
	if got.FunctionTools != nil || !slices.Equal(got.CliTools, []string{"tool_c"}) {
		t.Fatalf("got fn=%v cli=%v", got.FunctionTools, got.CliTools)
	}
	got = d.restrictToAvailable(agent.Agent{Config: agent.Config{FunctionTools: []string{}, CliTools: []string{}}})
	if got.FunctionTools == nil || len(got.FunctionTools) != 0 || len(got.CliTools) != 0 {
		t.Fatalf("空集应保持空集: fn=%v cli=%v", got.FunctionTools, got.CliTools)
	}

	// 变为可用后回到名单。
	browserOK = true
	got = d.restrictToAvailable(agent.Agent{Config: agent.Config{FunctionTools: []string{"browser_drive"}}})
	if !slices.Equal(got.FunctionTools, []string{"browser_drive"}) {
		t.Fatalf("函数工具 = %v", got.FunctionTools)
	}
}
