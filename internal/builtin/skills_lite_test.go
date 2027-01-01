//go:build toolslite

package builtin

import "testing"

// TestShippedSkills_LiteDropsManualsForAbsentTools 精简档不发布浏览器手册：清单里 browser-use
// 不带 lite 标记，智能体的技能索引里因此没有一份只讲 browser_drive 的说明；与具体工具无关的
// 知识照常发布。
func TestShippedSkills_LiteDropsManualsForAbsentTools(t *testing.T) {
	if _, ok := SkillByCode("browser-use"); ok {
		t.Fatal("精简档没有浏览器，不应发布 browser-use 手册")
	}
	if _, ok := SkillByCode("bac"); !ok {
		t.Fatal("与具体工具无关的技能应照常发布")
	}
}
