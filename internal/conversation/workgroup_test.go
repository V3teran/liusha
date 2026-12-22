package conversation

import "testing"

// 公告一条一行：空行不算条，每条首尾的空白去掉（含 Windows 换行带回车），只有空白的公告是空的。
func TestNormalizeAnnouncement(t *testing.T) {
	cases := map[string]struct{ in, want string }{
		"一条":       {"所有公开报告使用中文。", "所有公开报告使用中文。"},
		"多条夹空行":    {"先说结论。\n\n\n再说依据。\n", "先说结论。\n再说依据。"},
		"首尾空白与回车":  {"  \t先说结论。 \r\n  再说依据。\t\n", "先说结论。\n再说依据。"},
		"条中间的空白不动": {"先说 结论，再说 依据。", "先说 结论，再说 依据。"},
		"只有空白":     {" \n\t\n", ""},
	}
	for name, c := range cases {
		if got := NormalizeAnnouncement(c.in); got != c.want {
			t.Errorf("%s: NormalizeAnnouncement(%q) = %q，期望 %q", name, c.in, got, c.want)
		}
	}
}
