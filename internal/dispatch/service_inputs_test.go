package dispatch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/audit"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/task"

	"github.com/V3teran/liusha/internal/finding"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRenderFindingsSummary_SeverityOrderAndCap 问答摘要的 top-k 纪律：
// 严重度降序（同级保持传入序），截断只丢低危，溢出计数行显式留痕。
func TestRenderFindingsSummary_SeverityOrderAndCap(t *testing.T) {
	fs := make([]finding.Finding, 0, findingsTopN+5)
	fs = append(fs,
		finding.Finding{Severity: "low", Summary: "低危"},
		finding.Finding{Severity: "critical", Summary: "严重"},
		finding.Finding{Severity: "info", Summary: "信息"},
	)
	// 再补 22 条 medium：总数 25 > top 20，medium 的 2 条最旧被截
	for i := 0; i < 22; i++ {
		fs = append(fs, finding.Finding{Severity: "medium", Summary: "中危"})
	}

	got := renderFindingsSummary(fs)

	// 严重度降序：critical 先于 medium，medium 先于 low/info（low/info 被截）
	assert.True(t, strings.Contains(got, "1. [critical] 严重"))
	assert.Less(t, strings.Index(got, "[critical]"), strings.Index(got, "[medium]"),
		"critical 必须排在 medium 之前")
	assert.NotContains(t, got, "[low]", "低危应被 top-k 截断")
	assert.NotContains(t, got, "[info]", "info 应被 top-k 截断")
	assert.Contains(t, got, "另有 5 条较低严重度的 finding", "溢出必须计数留痕")

	lines := strings.Split(strings.TrimSpace(got), "\n")
	require.Equal(t, findingsTopN+1, len(lines), "top-20 + 溢出行")
}

// TestRenderFindingsSummary_EmptyAndSmall 无 finding 与少量 finding 不截断。
func TestRenderFindingsSummary_EmptyAndSmall(t *testing.T) {
	assert.Equal(t, "（暂无 finding）", renderFindingsSummary(nil))
	got := renderFindingsSummary([]finding.Finding{{Severity: "HIGH", Summary: "大写等级"}})
	assert.Contains(t, got, "[HIGH] 大写等级")
	assert.NotContains(t, got, "另有")
}

// TestSeverityRank 自由文本等级定序（前缀、大小写不敏感、未知兜底）。
func TestSeverityRank(t *testing.T) {
	assert.Equal(t, 5, severityRank("Critical"))
	assert.Equal(t, 4, severityRank("high"))
	assert.Equal(t, 3, severityRank("MEDIUM risk"))
	assert.Equal(t, 2, severityRank("low"))
	assert.Equal(t, 1, severityRank("informational"))
	assert.Equal(t, 0, severityRank("离谱等级"))
}

// TestValidateBriefs 入口契约：超长显式拒绝（指令不可静默截断），限内放行；整批中任何一条超长
// 即整批拒绝，错误带行号，且可识别为 ErrGoalTooLong（入口据此回 400）。
func TestValidateBriefs(t *testing.T) {
	require.NoError(t, validateBriefs([]string{strings.Repeat("测", task.MaxGoalRunes), "短"}))
	err := validateBriefs([]string{"短", strings.Repeat("测", task.MaxGoalRunes+1)})
	require.ErrorIs(t, err, task.ErrGoalTooLong)
	assert.Contains(t, err.Error(), "第 2 行")
}
func TestEffectiveBrief(t *testing.T) {
	refs := []attachment.Ref{
		{Name: "字典.txt", Size: 3},
		{Name: "targets.txt", Size: 5},
	}
	// 有文本：原样返回，附件不参与折算
	if got := effectiveBrief("扫这个", refs); got != "扫这个" {
		t.Fatalf("有文本应原样: %q", got)
	}
	// 无附件：原样返回（含空串——折算只对纯附件消息生效）
	if got := effectiveBrief("", nil); got != "" {
		t.Fatalf("无附件应原样: %q", got)
	}
	// 纯附件：附件名清单占位（标题/分类/下发共用这份折算）
	want := "[附件] 字典.txt、targets.txt"
	if got := effectiveBrief("   ", refs); got != want {
		t.Fatalf("纯附件折算不符: %q", got)
	}
	// 空白文本按纯附件对待（TrimSpace 口径与接口边界的空消息判定 isEmptyMessage 一致）
}

// 批次与定时模板的名称在写入时确定：未填写时取首个目标的前 40 个字（与对话发起的批次同一规则）。
func TestBatchTitle(t *testing.T) {
	long := strings.Repeat("长", 45)
	for _, c := range []struct {
		name   string
		title  string
		briefs []string
		want   string
	}{
		{"填写了用填写的", "夜间复扫", []string{"扫描 http://a.test"}, "夜间复扫"},
		{"未填写取首个目标", "", []string{"扫描 http://a.test", "扫描 http://b.test"}, "扫描 http://a.test"},
		{"首个目标截取前 40 个字", "", []string{long}, strings.Repeat("长", 40)},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := batchTitle(c.title, c.briefs); got != c.want {
				t.Errorf("得 %q，期望 %q", got, c.want)
			}
		})
	}
}

// 对话内调用的审计归属：入口记下所在对话，生成器只补角色标签，不覆盖已有归属。
func TestAuditContext_KeepsConversation(t *testing.T) {
	ctx := withConversation(context.Background(), "c-1")
	meta := fwllm.CallMetaFromContext(auditContext(ctx, "assistant"))
	if meta.ConversationID != "c-1" || meta.Role != "assistant" {
		t.Errorf("应保留对话并补上角色，得 %+v", meta)
	}
	if got := fwllm.CallMetaFromContext(auditContext(context.Background(), "assistant")); got.ConversationID != "" || got.Role != "assistant" {
		t.Errorf("没有对话时只有角色，得 %+v", got)
	}
}

// 对话消息的异步分发脱离请求生命周期，但操作者要带进来：分发里建任务、追加要求的审计靠它记下
// 是谁做的（此前普通会话里升级出来的任务，创建审计记成 system）。没有操作者就不带。
func TestFollowUpContext_CarriesActor(t *testing.T) {
	ctx, cancel := followUpContext("c-1", "user:admin")
	defer cancel()
	if actor, ok := audit.ActorFromContext(ctx); !ok || actor != "user:admin" {
		t.Errorf("应带上操作者，得 %q %v", actor, ok)
	}
	if meta := fwllm.CallMetaFromContext(ctx); meta.ConversationID != "c-1" {
		t.Errorf("应记下所在对话，得 %+v", meta)
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > dispatchAnswerTimeout {
		t.Errorf("应有分发总预算的截止时间，得 %v %v", deadline, ok)
	}

	ctx, cancel = followUpContext("c-1", "")
	defer cancel()
	if _, ok := audit.ActorFromContext(ctx); ok {
		t.Errorf("没有操作者时不该带")
	}
}
