package dispatch

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/assistant"
	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/framework/workgroup"
)

// breakingNamer 是读不到成员配置的 AgentNamer 替身。
type breakingNamer struct{}

func (breakingNamer) Agents(context.Context) ([]agent.Agent, error) {
	return nil, errors.New("库炸了")
}

// inlineStub 是只管内联正文的附件替身。
type inlineStub struct {
	texts string
	err   error
}

func (s *inlineStub) Materialize(context.Context, attachment.Dest, []attachment.Ref) ([]attachment.Ref, error) {
	return nil, nil
}
func (s *inlineStub) RemoveStaging(string) error { return nil }
func (s *inlineStub) InlineTexts(context.Context, attachment.Dest, []attachment.Ref) (string, error) {
	return s.texts, s.err
}
func (s *inlineStub) Manifest(context.Context, attachment.Dest, []attachment.Ref) (string, error) {
	return "", nil
}

// 成员配置读不到时，点名照样按成员代码名认得：芯片点的名送得到，手敲的点名也认得出——
// 显示名的读取失败只降级识别口径，不废掉点名本身。
func TestGroupOf_FallsBackToCodesWhenNamesUnreadable(t *testing.T) {
	ctx := t.Context()
	g := (&Service{AgentNames: breakingNamer{}}).groupOf(ctx, true)
	assert.Equal(t, assistant.MemberName, g.names[assistant.MemberCode])
	for _, code := range workingMembers {
		assert.Equal(t, code, g.names[code], "%s 按代码名认", code)
	}
}

// 附件内联渲染是回答上下文的增强：读不到（渲染失败）与没内容（都是大文件，不内联）时
// 回答退化为仅指令文本，不报错。
func TestWithInlineTexts_DecgradesToPlainText(t *testing.T) {
	ctx := t.Context()
	refs := []attachment.Ref{{Name: "a.txt"}}
	dest := attachment.Dest{ConversationID: "c1"}

	got := (&Service{Attachments: &inlineStub{texts: "文件内容"}}).withInlineTexts(ctx, "指令", dest, refs)
	assert.Equal(t, "指令\n\n文件内容", got)

	got = (&Service{Attachments: &inlineStub{}}).withInlineTexts(ctx, "指令", dest, refs)
	assert.Equal(t, "指令", got, "没有可内联的文本时原样返回")

	got = (&Service{Attachments: &inlineStub{err: errors.New("盘坏了")}}).withInlineTexts(ctx, "指令", dest, refs)
	assert.Equal(t, "指令", got, "渲染失败退化为仅指令文本")

	// 没带附件根本不装配：不碰附件域。
	got = (&Service{Attachments: nil}).withInlineTexts(ctx, "指令", dest, nil)
	assert.Equal(t, "指令", got)
}

// resolveScenarioCode：入口没点名时取缺省场景的编号，缺省不可用即无场景；点名了就原样交出
// （可用性由调用方核对）。没装配场景域时无场景。
func TestResolveScenarioCode_ChoiceOrder(t *testing.T) {
	ctx := t.Context()
	s := &Service{Scenarios: fakeScenarioResolver{
		"pentest": {Code: "pentest", Name: "缺省", Body: "b", Enabled: true},
	}}
	code, err := s.resolveScenarioCode(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, "pentest", code)

	code, err = s.resolveScenarioCode(ctx, ptr(" 自选 "))
	require.NoError(t, err)
	assert.Equal(t, "自选", code, "点名的选择去两头空白后原样交出")

	code, err = s.resolveScenarioCode(ctx, ptr(""))
	require.NoError(t, err)
	assert.Empty(t, code)

	code, err = (&Service{}).resolveScenarioCode(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, code, "没装配场景域时无场景")

	// 缺省场景不可用（停用/删除）即无场景，不算错误。
	code, err = (&Service{Scenarios: fakeScenarioResolver{}}).resolveScenarioCode(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, code)
}

// 交给模型或写入目标的正文要自包含：引用的工作项把名称、类别与编号写成文字附在后面。
func TestWithRefs_KnownAndUnknownKinds(t *testing.T) {
	got := withRefs("去测登录页", []workgroup.Ref{
		{Kind: "action", Title: "跑扫描", ID: "n1"},
		{Kind: "weird", Title: "怪类别", ID: "n2"},
	})
	assert.Contains(t, got, "去测登录页\n\n引用的工作项：")
	assert.Contains(t, got, "- 跑扫描（动作）n1")
	assert.Contains(t, got, "- 怪类别（weird）n2", "认不出的类别按原样写")
	assert.Equal(t, "正文", withRefs("正文", nil))
}
