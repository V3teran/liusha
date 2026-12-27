package taskfiles

import (
	"strings"
	"testing"
)

// FuzzStagingRel：暂存路径映射的两个硬保证——认出的路径映射出去后不再带暂存顶层（调用方拿它
// 拼真实路径，残留前缀会越出暂存目录）、不以斜杠开头；认不出的如实说认不出。
func FuzzStagingRel(f *testing.F) {
	f.Add(".staging/c1/u/报告.pdf")
	f.Add(".staging/")
	f.Add(".staging")
	f.Add("ab1cd2e3-0000-4000-8000-000000000001/out/x.txt")
	f.Add(`.staging\c1\u\f`)
	f.Add(".staging/../secret")
	f.Add("//.staging/x")
	f.Add("")
	f.Fuzz(func(t *testing.T, rel string) {
		srel, ok := StagingRel(rel)
		if !ok {
			return
		}
		if strings.HasPrefix(srel, StagingTop) {
			t.Fatalf("映射结果不应残留暂存顶层: %q -> %q", rel, srel)
		}
		if strings.HasPrefix(srel, "/") || strings.HasPrefix(srel, "\\") {
			t.Fatalf("映射结果不应以斜杠开头: %q -> %q", rel, srel)
		}
	})
}
