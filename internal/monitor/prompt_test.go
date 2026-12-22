package monitor

import (
	"context"
	"testing"
)

// 监察的系统提示词即章程；场景块拼在后面，约束块在场景块之后，都没有时就是章程本身。复核收尾时
// 输出契约紧跟章程（与其它角色同一顺序）。
func TestBuildSystemPrompt_AppendsScenarioAndConstraints(t *testing.T) {
	ctx := context.Background()
	prompt := func(a *Agent) string {
		t.Helper()
		got, err := a.buildSystemPrompt(ctx, "")
		if err != nil {
			t.Fatalf("组装系统提示: %v", err)
		}
		return got
	}
	if got := prompt(&Agent{charter: "章程"}); got != "章程" {
		t.Fatalf("无场景时应为章程本身: %q", got)
	}
	block := "<scenario name=\"渗透测试\">\n正文\n</scenario>"
	if got := prompt(&Agent{charter: "章程", scenario: block}); got != "章程\n\n"+block {
		t.Fatalf("场景块应拼在末尾: %q", got)
	}
	constraints := "<constraints>\n批次约束：\n只读\n</constraints>"
	src := func(context.Context) (string, error) { return constraints, nil }
	if got := prompt(&Agent{charter: "章程", scenario: block, constraints: src}); got != "章程\n\n"+block+"\n\n"+constraints {
		t.Fatalf("约束块应拼在场景块之后: %q", got)
	}
	if got := prompt(&Agent{charter: "章程", scenario: block, constraints: src,
		announcement: func(context.Context) (string, error) { return "所有报告使用中文。", nil }}); got != "章程\n\n"+block+"\n\n"+constraints+"\n\n<announcement>\n所有报告使用中文。\n</announcement>" {
		t.Fatalf("群公告应拼在约束块之后: %q", got)
	}
	got, err := (&Agent{charter: "章程", scenario: block}).buildSystemPrompt(ctx, "契约")
	if err != nil || got != "章程\n\n契约\n\n"+block {
		t.Fatalf("契约应紧跟章程、排在场景之前: %q %v", got, err)
	}
}
