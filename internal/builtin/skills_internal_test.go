package builtin

import (
	"slices"
	"testing"

	"github.com/V3teran/liusha/internal/tools/manifest"
)

// TestShippedSkills 守住随程序发布的技能：发布出来的那些，声明的工具都在本档的清单里。
// 默认构建的清单是全集（全部发布）；带 toolslite 标签的构建清单是子集，讲了子集外工具的不发布。
// 两套标签下这个用例都成立，不写死哪一边。
func TestShippedSkills(t *testing.T) {
	published := Skills()
	if len(published) == 0 {
		t.Fatal("没有发布任何技能：embed 路径失效，或精简档把技能全丢了")
	}
	shipped := manifest.Default().Names()
	for _, s := range published {
		for _, tool := range s.Tools {
			if !slices.Contains(shipped, tool) {
				t.Errorf("%s 讲了本档没有的工具 %q，不应发布", s.Code, tool)
			}
		}
	}
}

// TestShippedSkills_AccessorsAgree 发布与按 code 取是同一份：取不到的技能也不该出现在发布列表里。
func TestShippedSkills_AccessorsAgree(t *testing.T) {
	for _, s := range Skills() {
		if got, ok := SkillByCode(s.Code); !ok || got.Name != s.Name || got.Body != s.Body {
			t.Errorf("SkillByCode(%q) 与 Skills() 不一致：ok=%v", s.Code, ok)
		}
	}
}
