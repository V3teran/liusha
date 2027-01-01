//go:build !toolslite

package builtin

// shippedSkills 返回随程序发布的内置技能：全量档是全部。
//
// 另一份是精简档（见 skills_lite.go）：由 toolslite 构建标签选出，测评用的精简镜像按它发布。
func shippedSkills(skills []Skill) []Skill { return skills }
