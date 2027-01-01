package taskfiles

import (
	"strings"
	"testing"
)

// FuzzStagingRel：暂存路径映射的三条硬保证——
//   - 只有第一段是暂存顶层的路径才算暂存路径，认不出的如实说认不出；
//   - 认出的结果是不带前导斜杠的相对路径（调用方拿它拼暂存目录，斜杠开头会被当成绝对路径）；
//   - 把暂存顶层接回去再映射一次仍是同一个相对路径：映射是树路径与暂存目录之间的一一对应。
//
// 早先还要求「结果不带暂存顶层」，理由写的是残留前缀会越出暂存目录。这条理由不成立：结果只交给
// 暂存目录（拼的是暂存根），暂存目录里名为 .staging 的子目录仍在暂存根之内，映射也仍然一一对应。
func FuzzStagingRel(f *testing.F) {
	f.Add(".staging/c1/u/报告.pdf")
	f.Add(".staging/")
	f.Add(".staging")
	f.Add("ab1cd2e3-0000-4000-8000-000000000001/out/x.txt")
	f.Add(`.staging\c1\u\f`)
	f.Add(".staging/../secret")
	f.Add("//.staging/x")
	f.Add(".staging//")
	f.Add("")
	f.Fuzz(func(t *testing.T, rel string) {
		srel, ok := StagingRel(rel)
		first := strings.SplitN(strings.TrimPrefix(strings.ReplaceAll(rel, "\\", "/"), "/"), "/", 2)[0]
		if ok != (first == StagingTop) {
			t.Fatalf("只有第一段是暂存顶层的路径才算暂存路径: %q -> %q, %v", rel, srel, ok)
		}
		if !ok {
			return
		}
		if strings.HasPrefix(srel, "/") || strings.HasPrefix(srel, "\\") {
			t.Fatalf("映射结果不应以斜杠开头: %q -> %q", rel, srel)
		}
		again, ok := StagingRel(StagingTop + "/" + srel)
		if !ok || again != srel {
			t.Fatalf("接回暂存顶层再映射应得到同一个相对路径: %q -> %q -> %q, %v", rel, srel, again, ok)
		}
	})
}
