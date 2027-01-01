//go:build toolslite

package builtin

import (
	"slices"

	"github.com/V3teran/liusha/internal/tools/manifest"
)

// shippedSkills 返回精简档发布的内置技能：讲了它没有的工具的技能不发布。
//
// 精简档（测评用的精简镜像）的工具是清单的子集（见 internal/tools/manifest）。技能是工具的
// 使用手册：手册讲的那个工具这档没有，智能体的技能索引里就不该有它——读了只会去调一个不存在
// 的工具。出厂内容因此随构建标签不同而不同，与内置工具清单同一个机制。
func shippedSkills(skills []Skill) []Skill {
	shipped := manifest.Default().Names()
	out := make([]Skill, 0, len(skills))
	for _, s := range skills {
		if slices.ContainsFunc(s.Tools, func(tool string) bool { return !slices.Contains(shipped, tool) }) {
			continue
		}
		out = append(out, s)
	}
	return out
}
