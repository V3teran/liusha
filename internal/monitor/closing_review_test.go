package monitor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/planner"
)

func wrapUpReview() planner.ClosingReview {
	return planner.ClosingReview{
		WrapUp: true,
		Task:   &planner.ClosingItem{ID: "root", Statement: "识别产品与版本", Reason: "目标已有答案"},
		Leads:  []planner.ClosingItem{{ID: "lead-a", Statement: "还有一条路", Kind: "moot", Reason: "目标已有答案"}},
		Directions: []planner.ClosingItem{
			{ID: "dir-a", Statement: "查访问控制", Kind: "moot", Reason: "目标已有答案"},
			{ID: "dir-b", Statement: "查文件上传", Kind: "exhausted", Reason: "名下动作都做完了", Objection: "名下只有一个动作"},
		},
	}
}

// 复核的输入只陈述数据：收尾理由与逐条关闭，各带短号；规划者回应的条目带着复核方上次的异议。
func TestReviewObjective_ListsEveryClosing(t *testing.T) {
	got := reviewObjective(wrapUpReview())
	assert.Contains(t, got, "规划者提议收尾。\n\n## 收尾\n- [T] 任务目标：识别产品与版本\n  收尾的理由：目标已有答案\n")
	assert.Contains(t, got, "- [L1] 还有一条路（关闭类别：moot；理由：目标已有答案）\n")
	assert.Contains(t, got, "- [D1] 查访问控制（关闭类别：moot；理由：目标已有答案）\n- [D2]")
	assert.Contains(t, got, "- [D2] 查文件上传（关闭类别：exhausted；理由：名下动作都做完了）\n  你上次的异议：名下只有一个动作\n")
}

// 常规规划里只有对异议的回应交审：输入写明这一点，没有收尾理由。
func TestReviewObjective_ResponsesOutsideWrapUp(t *testing.T) {
	got := reviewObjective(planner.ClosingReview{Directions: []planner.ClosingItem{{ID: "d", Statement: "查上传", Kind: "abandoned", Reason: "价值不够", Objection: "名下没动作"}}})
	assert.Contains(t, got, "规划者在常规规划里关闭了你有过异议的条目。\n")
	assert.NotContains(t, got, "收尾的理由")
}

// 收尾本身已审定、只剩关闭待审：输入写明这一点，不再列 [T]。
func TestReviewObjective_SettledWrapUp(t *testing.T) {
	r := wrapUpReview()
	r.Task = nil
	got := reviewObjective(r)
	assert.Contains(t, got, "规划者提议收尾（收尾本身你已审定），下面是其中待审的关闭。\n")
	assert.NotContains(t, got, "[T]")
	assert.NotContains(t, reviewHandles(r), "T")
}

// 复核结论：短号解析回节点；空异议即通过；点名输入之外的编号、缺理由、重复点名都不成立。
func TestParseReview(t *testing.T) {
	handles := reviewHandles(wrapUpReview())

	v, err := parseReview(`{"reasoning":"都站得住","objections":[]}`, handles)
	require.NoError(t, err)
	assert.Empty(t, v)

	v, err = parseReview("说明\n```json\n{\"reasoning\":\"x\",\"objections\":[{\"id\":\" d1 \",\"reason\":\" 目标要查全，这个方向一个动作都没有 \"},{\"id\":\"t\",\"reason\":\"还有路\"}]}\n```", handles)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"dir-a": "目标要查全，这个方向一个动作都没有", "root": "还有路"}, v)

	// 分析里引用了别的 JSON 对象：不妨碍认出复核对象
	v, err = parseReview("核对：{\"lead\":\"L1\",\"state\":\"open\"}\n{\"reasoning\":\"x\",\"objections\":[{\"id\":\"d1\",\"reason\":\"还有路\"}]}", handles)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"dir-a": "还有路"}, v)

	for _, bad := range []string{
		`{"objections":[{"id":"D9","reason":"x"}]}`,
		`{"objections":[{"id":"D1","reason":"  "}]}`,
		`{"objections":[{"id":"D1","reason":"x"},{"id":"d1","reason":"y"}]}`,
		`不是 JSON`,
	} {
		_, err := parseReview(bad, handles)
		assert.Error(t, err, bad)
	}
}
