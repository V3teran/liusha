package evaluator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/explorationgraph"
)

// 场景块拼在评估者系统提示词末尾，约束块与审批规则块依次在后；都没有时不加。
func TestJudgeSystemPrompt_AppendsScenarioConstraintsAndRules(t *testing.T) {
	ctx := context.Background()
	prompt := func(j *RouterJudge) string {
		t.Helper()
		got, err := j.systemPrompt(ctx)
		if err != nil {
			t.Fatalf("组装系统提示: %v", err)
		}
		return got
	}
	plain := prompt(NewRouterJudge(nil, zerolog.Nop()).WithCharter("章程"))
	if strings.Contains(plain, "<scenario") {
		t.Fatalf("无场景时不应有场景块:\n%s", plain)
	}
	block := "<scenario name=\"渗透测试\">\n正文\n</scenario>"
	withScenario := prompt(NewRouterJudge(nil, zerolog.Nop()).WithCharter("章程").WithScenario(block))
	if withScenario != plain+"\n\n"+block {
		t.Fatalf("场景块应拼在末尾:\n%s", withScenario)
	}

	constraints := "<constraints>\n批次约束：\n只读\n</constraints>"
	rules := []approval.Rule{{Code: "H1", Name: "写操作", Description: "改动目标数据之前", Enabled: true}}
	full := prompt(NewRouterJudge(nil, zerolog.Nop()).WithCharter("章程").WithScenario(block).
		WithConstraints(func(context.Context) (string, error) { return constraints, nil }).
		WithApprovalRules(func(context.Context) ([]approval.Rule, error) { return rules, nil }))
	if want := withScenario + "\n\n" + constraints + "\n\n" + approval.RenderRules(rules); full != want {
		t.Fatalf("约束块与审批规则块应依次拼在场景块之后:\n%s", full)
	}

	_, err := NewRouterJudge(nil, zerolog.Nop()).WithCharter("章程").
		WithConstraints(func(context.Context) (string, error) { return "", errors.New("库不可用") }).systemPrompt(ctx)
	if !errors.Is(err, ErrContextUnavailable) {
		t.Fatalf("读不到约束应返回 ErrContextUnavailable，得 %v", err)
	}

	// 群公告拼在约束块之后、审批规则之前；读不到时同样不开始判定。
	notice := "<announcement>\n只坐实能复现的结论。\n</announcement>"
	withNotice := prompt(NewRouterJudge(nil, zerolog.Nop()).WithCharter("章程").WithScenario(block).
		WithConstraints(func(context.Context) (string, error) { return constraints, nil }).
		WithAnnouncement(func(context.Context) (string, error) { return "只坐实能复现的结论。", nil }))
	if want := withScenario + "\n\n" + constraints + "\n\n" + notice; withNotice != want {
		t.Fatalf("群公告应拼在约束块之后:\n%s", withNotice)
	}
	_, err = NewRouterJudge(nil, zerolog.Nop()).WithCharter("章程").
		WithAnnouncement(func(context.Context) (string, error) { return "", errors.New("库不可用") }).systemPrompt(ctx)
	if !errors.Is(err, ErrContextUnavailable) {
		t.Fatalf("读不到群公告应返回 ErrContextUnavailable，得 %v", err)
	}
}

// 判定 JSON 的 refute_reason 原样带出，取值的合法性由落标处统一判定。
func TestParseVerdict_RefuteReason(t *testing.T) {
	v, err := parseVerdict(`{"verdict":"refuted","confidence":0.6,"reasoning":"目标限流","refute_reason":"not_reproducible"}`)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if v.RefuteReason != explorationgraph.RefuteNotReproducible {
		t.Fatalf("refute_reason 应原样带出，得 %q", v.RefuteReason)
	}
}
