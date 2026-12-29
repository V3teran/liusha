package workgroup

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAddressees(t *testing.T) {
	t.Parallel()
	working := []string{"planner", "executor", "evaluator", "monitor"}
	for _, tc := range []struct {
		name     string
		mentions []string
		want     []string
	}{
		{"没有提及", nil, []string{}},
		{"只提到助手不算", []string{"assistant"}, []string{}},
		{"点到工作成员", []string{"executor"}, []string{"executor"}},
		{"所有人展开为全体", []string{"all"}, working},
		{"按首次出现的顺序、不重复", []string{"monitor", "executor", "monitor"}, []string{"monitor", "executor"}},
		{"群外的名字不算", []string{"executor", "stranger"}, []string{"executor"}},
		{"全体与点名并列不重复", []string{"executor", "all"}, []string{"executor", "planner", "evaluator", "monitor"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, Addressees(tc.mentions, working))
		})
	}
}

var names = Names{
	"all": MentionAllName, "assistant": "助手", "planner": "规划者",
	"executor": "执行者", "executor2": "执行者二号",
}

func TestExtractMentions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		text string
		want []string
	}{
		{"没有点名", "帮我查一下导出接口", nil},
		{"开头点名后接空格", "@执行者 帮我查一下导出接口", []string{"executor"}},
		{"点名后不留空格", "@执行者帮我查一下", []string{"executor"}},
		{"多处点名按先后", "@规划者看看，再 @所有人", []string{"planner", "all"}},
		{"同一个人只算一次", "@执行者 和 @执行者", []string{"executor"}},
		{"长的名字优先", "@执行者二号 看看", []string{"executor2"}},
		{"邮箱里的不算", "联系 a@executor.com 看看", nil},
		{"只认完整的名字", "@执行者们 看看", []string{"executor"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, ExtractMentions(tc.text, names))
		})
	}
}

func TestStripMentions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		text string
		want string
	}{
		{"没有点名时原样（只修首尾）", "GET /a  HTTP/1.1\nHost: x\n\n<body>", "GET /a  HTTP/1.1\nHost: x\n\n<body>"},
		{"开头点名连同其后的空白", "@执行者 \n帮我查一下导出接口", "帮我查一下导出接口"},
		{"点名后不留空格", "@执行者帮我查一下", "帮我查一下"},
		{"句中点名", "先 @规划者 看看，再 @所有人", "先 看看，再"},
		{"结尾点名", "帮我查一下导出接口 @执行者", "帮我查一下导出接口"},
		{"只剩点名", "  @执行者 @所有人 ", ""},
		{"邮箱里的不算", "联系 a@executor.com", "联系 a@executor.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, StripMentions(tc.text, names))
		})
	}
}

// 两个成员的显示名完全相同（配置重名）：同一句点名每次都认到同一个成员，按成员代码定序。
// 只按名字长度排序时不稳定，而遍历 map 的次序每次不同——识别结果会随机落在两者之一，
// 同一条消息识别两次还可能不一样。
func TestExtractMentions_SameDisplayNameIsDeterministic(t *testing.T) {
	t.Parallel()
	twin := Names{"zeta": "测试员", "alpha": "测试员", "planner": "规划者"}
	for range 200 {
		require.Equal(t, []string{"alpha"}, ExtractMentions("@测试员 看看", twin), "重名时应按成员代码定序，每次认到同一个")
	}
}
