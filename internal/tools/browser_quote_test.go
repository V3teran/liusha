package tools

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// shellJoin 的产物交给沙盒的 POSIX sh 解析：每个参数必须原样到达浏览器的命令行。模型写的 JS 与
// 输入文本里有 $、反引号、单引号、双引号与换行——按 Go 字符串字面量的规则转义时，sh 会展开其中的
// $ 与反引号、把换行读成反斜杠加 n 两个字符，而且不报任何错。
func TestShellJoin_ArgumentsReachTheShellVerbatim(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("没有 POSIX sh：这项要真的经 sh 解析一遍")
	}
	parts := []string{
		"eval",
		"const a = $('.x').text(); `t ${a}`",
		"line1\nline2\ttab 'quoted' \"double\" \\ back",
		"--timeout-ms",
		"5000",
		"$HOME `id` $(whoami) ; rm -rf /",
		"",
		"trailing space ",
	}
	script := `set -- ` + shellJoin(parts...) + `; printf '%s\0' "$@"`
	out, err := exec.Command(sh, "-c", script).Output() // #nosec G204 // 被测的正是拼给 sh 的文本；参数都是字面量
	require.NoError(t, err, "sh 解析 shellJoin 的产物不该出错")

	// 空参数被 shellJoin 省掉（它的约定），其余逐个原样到达。
	var want []string
	for _, p := range parts {
		if p != "" {
			want = append(want, p)
		}
	}
	got := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	require.Equal(t, want, got)
}
