package workgroup

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDiscussionNormalize(t *testing.T) {
	t.Parallel()
	all := []string{"all", "assistant", "planner", "executor", "evaluator", "monitor"}
	for _, tc := range []struct {
		name    string
		input   Discussion
		hasTask bool
		want    []string
	}{
		{"空列表", Discussion{Content: "  好  "}, false, []string{}},
		{"仅助手", Discussion{Content: "好", Mentions: []string{"assistant"}}, false, []string{"assistant"}},
		{"去重保序", Discussion{Content: "好", Mentions: append(all, "all", "planner")}, true, all},
		{"未关联不能提及全部", Discussion{Content: "好", Mentions: []string{"all"}}, false, nil},
		{"未关联不能提及角色", Discussion{Content: "好", Mentions: []string{"assistant", "monitor"}}, false, nil},
		{"未登记对象", Discussion{Content: "好", Mentions: []string{"assistant", "other"}}, true, nil},
		{"空提及", Discussion{Content: "好", Mentions: []string{""}}, true, nil},
		{"空白", Discussion{Content: "  \n"}, true, nil},
		{"空字符", Discussion{Content: "好\x00"}, true, nil},
		{"零序号", Discussion{Content: "好", ReplyTo: new(int64)}, true, nil},
		{"负序号", Discussion{Content: "好", ReplyTo: new(int64(-1))}, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			members := []string{"assistant"}
			if tc.hasTask {
				members = all
			}
			got, err := tc.input.Normalize(members)
			if tc.want == nil {
				require.ErrorIs(t, err, ErrInvalid)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "好", got.Content)
			require.Equal(t, tc.want, got.Mentions)
		})
	}
}

// 引用只收编号：整理成合法的编号清单（去空白、去空、去重保序）；格式不对、引用得太多整体拒绝，
// 不让半份引用落库。重复的编号不占名额。
func TestNormalizeRefIDs(t *testing.T) {
	t.Parallel()
	a, b := "0f3a41b6-3a3b-4a9f-9a51-6a7f1c0d2e11", "0f3a41b6-3a3b-4a9f-9a51-6a7f1c0d2e12"
	got, err := NormalizeRefIDs([]string{"  " + a + " ", "", b, a, "\t"})
	require.NoError(t, err)
	require.Equal(t, []string{a, b}, got)

	require.Equal(t, ErrRefInvalid, errors.Unwrap(ErrNoWorkItems), "没有任务的会话没有可引用的东西，也是一种引用不合法")

	_, err = NormalizeRefIDs([]string{a, "not-a-node"})
	require.ErrorIs(t, err, ErrRefInvalid)

	many := make([]string, MaxRefs+1)
	for i := range many {
		many[i] = fmt.Sprintf("0f3a41b6-3a3b-4a9f-9a51-%012d", i)
	}
	_, err = NormalizeRefIDs(many)
	require.ErrorIs(t, err, ErrRefInvalid)
	many[MaxRefs] = strings.ToUpper(many[0])
	got, err = NormalizeRefIDs(many)
	require.NoError(t, err, "同一编号的不同写法不占额外名额")
	require.Equal(t, many[:MaxRefs], got)

	dup := make([]string, MaxRefs+5)
	for i := range dup {
		dup[i] = a
	}
	got, err = NormalizeRefIDs(dup)
	require.NoError(t, err)
	require.Equal(t, []string{a}, got)
}

func TestNormalizeRefIDsCanonicalKeys(t *testing.T) {
	t.Parallel()
	const a = "0f3a41b6-3a3b-4a9f-9a51-6a7f1c0d2e11"
	const b = "0f3a41b6-3a3b-4a9f-9a51-6a7f1c0d2e12"
	got, err := NormalizeRefIDs([]string{
		"  " + strings.ToUpper(b) + "  ", strings.ReplaceAll(a, "-", ""), "{" + b + "}", "urn:uuid:" + a,
	})
	require.NoError(t, err)
	require.Equal(t, []string{b, a}, got, "返回可直接查询的规范编号，按首次出现保序")

	got, err = NormalizeRefIDs([]string{a, "[" + b + "]"})
	require.ErrorIs(t, err, ErrRefInvalid, "非法包裹符不能在规范化时被剥掉")
	require.Nil(t, got)
}

// 讨论草稿里的引用按编号去重保序；缺编号的是服务端的编程错误。
func TestDiscussionNormalizeRefs(t *testing.T) {
	t.Parallel()
	a := Ref{ID: "0f3a41b6-3a3b-4a9f-9a51-6a7f1c0d2e11", Kind: "action", Title: "导出订单"}
	b := Ref{ID: "0f3a41b6-3a3b-4a9f-9a51-6a7f1c0d2e12", Kind: "result", Title: "导出接口未校验权限"}
	got, err := Discussion{Content: "好", RefIDs: []string{a.ID}, Refs: []Ref{a, b, a}}.Normalize([]string{"assistant"})
	require.NoError(t, err)
	require.Equal(t, []Ref{a, b}, got.Refs)
	require.Nil(t, got.RefIDs, "落库的是取定的引用，不再是请求里的编号清单")

	_, err = Discussion{Content: "好", Refs: []Ref{{Kind: "action"}}}.Normalize([]string{"assistant"})
	require.ErrorIs(t, err, ErrRefInvalid)

	many := make([]Ref, MaxRefs+1)
	for i := range many {
		many[i] = Ref{ID: fmt.Sprintf("0f3a41b6-3a3b-4a9f-9a51-%012d", i)}
	}
	_, err = Discussion{Content: "好", Refs: many}.Normalize([]string{"assistant"})
	require.ErrorIs(t, err, ErrRefInvalid)
}
