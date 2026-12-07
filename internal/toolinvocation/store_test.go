package toolinvocation

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

// 截断落在多字节字符中间时退回到字符边界，不能留下半个字符。
func TestTruncateUTF8_KeepsRuneBoundary(t *testing.T) {
	s := strings.Repeat("诱", 3) // 每个 3 字节
	for limit := 0; limit <= len(s)+1; limit++ {
		got := truncateUTF8(s, limit)
		assert.True(t, utf8.ValidString(got), "limit=%d", limit)
		assert.LessOrEqual(t, len(got), limit, "limit=%d", limit)
		assert.Equal(t, min(limit, len(s))/3*3, len(got), "limit=%d 应保留全部完整字符", limit)
	}
}

// 输出没超过留存上限时一字不改地留下——结尾的退出码、文件路径都在。
func TestKeepOutput_UnderLimitKeepsEverything(t *testing.T) {
	out := "## [1] 开头\n" + strings.Repeat("页面注释中出现的串", 2000) + "\n[exit 0] 完整输出: /out/a.txt"

	got, truncated := keepOutput(out)

	assert.Equal(t, out, got)
	assert.Zero(t, truncated)
}

// 真正不合法的字节只替换掉坏字节，其余内容保留。
func TestKeepOutput_InvalidBytesReplaced(t *testing.T) {
	got, _ := keepOutput("前缀\xff\xfe后缀")

	assert.Equal(t, "前缀�后缀", got)
}

// 超过留存上限时留下开头，没存的字节数如实报出；截断落在多字节字符中间时退回到字符边界。
func TestKeepOutput_OverLimitTruncatesAndReports(t *testing.T) {
	old := maxOutputBytes
	maxOutputBytes = 10
	t.Cleanup(func() { maxOutputBytes = old })

	out := strings.Repeat("诱", 8) + " 尾巴"
	got, truncated := keepOutput(out)

	assert.True(t, utf8.ValidString(got), "不能留下半个字符")
	assert.True(t, strings.HasPrefix(out, got), "留下的应是原文的开头")
	assert.Equal(t, int64(len(out)-len(got)), truncated, "没存的字节数对得上")
	assert.Positive(t, truncated)
}

// 参数摘要取值、按书写顺序、不带键名；续读与分页的参数不进摘要，同一份内容的前后几次调用才认得出是同一份。
// 超过上限的截到上限（落在字符边界上）并以省略号收尾。
func TestArgsBrief(t *testing.T) {
	long := strings.Repeat("echo a; ", 60) // 480 字节，超过上限
	cases := []struct {
		name, args, want string
	}{
		{"按书写顺序取值", `{"url":"https://a.example/x","offset":100}`, "https://a.example/x"},
		{"分页参数不计入", `{"query":"tomcat cve","page":2}`, "tomcat cve"},
		{"数字与布尔原样", `{"top_k":5,"debug":true}`, "5 true"},
		{"长的截到上限", `{"command":"` + long + `"}`, long[:argsBriefMaxBytes] + "…"},
		{"不是对象时原样截短", `[1,2,3]`, "[1,2,3]"},
		{"空值不占位", `{"url":"https://a.example","tag":""}`, "https://a.example"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ArgsBrief([]byte(tc.args)))
		})
	}
}

// 摘要截到上限时落在字符边界上。
func TestArgsBrief_TruncatesOnRuneBoundary(t *testing.T) {
	got := ArgsBrief([]byte(`{"command":"` + strings.Repeat("中", 300) + `"}`))

	assert.Len(t, []rune(strings.TrimSuffix(got, "…")), argsBriefMaxBytes/3)
	assert.True(t, utf8.ValidString(got))
}

// 完全解析不出参数的值时摘要为空：清单里那一行只有工具名与字数，照样认得出。
func TestArgsBrief_NothingToShowIsEmpty(t *testing.T) {
	assert.Empty(t, ArgsBrief([]byte(`{"url":`)))
}

// 清洗坏字节会让内容变长：没超上限的原文清洗后可能超了，留下的一样不超上限。
func TestKeepOutput_CleaningCanPushOverLimit(t *testing.T) {
	old := maxOutputBytes
	maxOutputBytes = 10
	t.Cleanup(func() { maxOutputBytes = old })

	out := strings.Repeat("a", 9) + "\xff" // 10 字节；坏字节换成 3 字节的替换字符后是 12 字节
	got, truncated := keepOutput(out)

	assert.LessOrEqual(t, len(got), 10)
	assert.True(t, utf8.ValidString(got))
	assert.Positive(t, truncated)
}
