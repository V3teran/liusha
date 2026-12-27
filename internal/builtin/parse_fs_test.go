package builtin_test

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/builtin"
	"github.com/V3teran/liusha/internal/constants"
)

// brokenReadFS 把内部文件系统里的普通文件变成「打得开、读不动」：目录照常放行
// （Glob 列目录要用它），文件一读就报错——用来确定性触发各解析函数的 ReadFile 失败分支。
type brokenReadFS struct{ inner fs.FS }

func (f brokenReadFS) Open(name string) (fs.File, error) {
	file, err := f.inner.Open(name)
	if err != nil {
		return nil, err
	}
	if st, serr := file.Stat(); serr == nil && st.IsDir() {
		return file, nil
	}
	return brokenFile{file}, nil
}

type brokenFile struct{ fs.File }

func (brokenFile) Read([]byte) (int, error) { return 0, errors.New("测试注入：文件读不动") }

// frontmatterBody 拼一份 frontmatter + 正文的内容。
func frontmatterBody(yaml string) []byte {
	return []byte("---\n" + yaml + "\n---\n\n正文\n")
}

// AgentByCode 查不到角色时返回不存在，取得到时带出对应角色。
func TestAgentByCode_MissReportsNotFound(t *testing.T) {
	_, ok := builtin.AgentByCode(constants.AgentCodePlanner)
	require.True(t, ok)

	a, ok := builtin.AgentByCode("no-such-role")
	assert.False(t, ok)
	assert.Empty(t, a.Code)
}

func TestParseAgents_Errors(t *testing.T) {
	t.Run("文件读不动时整批失败", func(t *testing.T) {
		inner := fstest.MapFS{"agents/planner.md": &fstest.MapFile{Data: frontmatterBody("code: planner\nname: 规划者")}}
		_, err := builtin.ParseAgents(brokenReadFS{inner})
		require.ErrorContains(t, err, "测试注入")
	})

	t.Run("缺 frontmatter 时指出文件", func(t *testing.T) {
		fsys := fstest.MapFS{"agents/planner.md": &fstest.MapFile{Data: []byte("# 纯正文\n")}}
		_, err := builtin.ParseAgents(fsys)
		require.ErrorContains(t, err, "agents/planner.md")
		require.ErrorContains(t, err, "缺 frontmatter")
	})

	t.Run("frontmatter 不是合法 YAML 时指出文件", func(t *testing.T) {
		fsys := fstest.MapFS{"agents/planner.md": &fstest.MapFile{Data: []byte("---\nnot: [valid\n---\n\n正文\n")}}
		_, err := builtin.ParseAgents(fsys)
		require.ErrorContains(t, err, "agents/planner.md")
		require.ErrorContains(t, err, "frontmatter")
	})

	t.Run("code 与文件名不一致时拒绝", func(t *testing.T) {
		fsys := fstest.MapFS{"agents/planner.md": &fstest.MapFile{Data: frontmatterBody("code: executor\nname: 冒名")}}
		_, err := builtin.ParseAgents(fsys)
		require.ErrorContains(t, err, "与文件名不一致")
	})
}

// 从任意文件系统解析出厂 agent：frontmatter 变出厂配置、正文变章程；frontmatter 没写的
// 白名单归一为空数组而不是 nil（调用方遍历不出 nil 恐慌）。
func TestParseAgents_HappyPathNormalizesEmptyLists(t *testing.T) {
	fsys := fstest.MapFS{
		"agents/planner.md": &fstest.MapFile{Data: frontmatterBody("code: planner\nname: 规划者\ndescription: 排活\nmax_iterations: 50")},
	}
	agents, err := builtin.ParseAgents(fsys)
	require.NoError(t, err)
	require.Len(t, agents, 1)
	a := agents[0]
	assert.Equal(t, "planner", a.Code)
	assert.Equal(t, "规划者", a.Name)
	assert.Equal(t, "排活", a.Description)
	assert.Equal(t, "正文\n", a.Charter)
	assert.Equal(t, 50, a.MaxIterations)
	assert.NotNil(t, a.FunctionTools)
	assert.NotNil(t, a.CliTools)
	assert.NotNil(t, a.Skills, "没写的白名单也归一为空数组")
}

func TestParseSkills_Errors(t *testing.T) {
	t.Run("文件读不动时整批失败", func(t *testing.T) {
		inner := fstest.MapFS{"skills/vuln/skill-a/SKILL.md": &fstest.MapFile{Data: frontmatterBody("name: 甲\ndescription: 说明")}}
		_, err := builtin.ParseSkills(brokenReadFS{inner})
		require.ErrorContains(t, err, "测试注入")
	})

	t.Run("缺 frontmatter 时指出文件", func(t *testing.T) {
		fsys := fstest.MapFS{"skills/vuln/skill-a/SKILL.md": &fstest.MapFile{Data: []byte("# 纯正文\n")}}
		_, err := builtin.ParseSkills(fsys)
		require.ErrorContains(t, err, "skills/vuln/skill-a/SKILL.md")
		require.ErrorContains(t, err, "缺 frontmatter")
	})

	t.Run("frontmatter 不是合法 YAML 时指出文件", func(t *testing.T) {
		fsys := fstest.MapFS{"skills/vuln/skill-a/SKILL.md": &fstest.MapFile{Data: []byte("---\nnot: [valid\n---\n\n正文\n")}}
		_, err := builtin.ParseSkills(fsys)
		require.ErrorContains(t, err, "skills/vuln/skill-a/SKILL.md")
		require.ErrorContains(t, err, "frontmatter")
	})
}

// 技能的 code 与分类取自目录结构，同一分类内按 code 排序、分类之间按分类排序。
func TestParseSkills_HappyPathSortsByCategoryThenCode(t *testing.T) {
	fsys := fstest.MapFS{
		"skills/vuln/b-skill/SKILL.md": &fstest.MapFile{Data: frontmatterBody("name: 乙\ndescription: 漏洞知识")},
		"skills/vuln/a-skill/SKILL.md": &fstest.MapFile{Data: frontmatterBody("name: 甲\ndescription: 漏洞知识")},
		"skills/tool/z-tool/SKILL.md":  &fstest.MapFile{Data: frontmatterBody("name: 丙\ndescription: 工具知识")},
	}
	skills, err := builtin.ParseSkills(fsys)
	require.NoError(t, err)
	require.Len(t, skills, 3)
	// tool < vuln，同一分类内 a-skill < b-skill。
	assert.Equal(t, []string{"z-tool", "a-skill", "b-skill"},
		[]string{skills[0].Code, skills[1].Code, skills[2].Code})
	assert.Equal(t, "vuln", skills[1].Category, "分类取上一级目录名")
	assert.Equal(t, "甲", skills[1].Name)
	assert.Equal(t, "正文\n", skills[1].Body)
}

func TestParseScenarios_Errors(t *testing.T) {
	t.Run("文件读不动时整批失败", func(t *testing.T) {
		inner := fstest.MapFS{"scenarios/alpha.md": &fstest.MapFile{Data: frontmatterBody("name: 甲\ndescription: 说明")}}
		_, err := builtin.ParseScenarios(brokenReadFS{inner})
		require.ErrorContains(t, err, "测试注入")
	})

	t.Run("缺 frontmatter 时指出文件", func(t *testing.T) {
		fsys := fstest.MapFS{"scenarios/alpha.md": &fstest.MapFile{Data: []byte("# 纯正文\n")}}
		_, err := builtin.ParseScenarios(fsys)
		require.ErrorContains(t, err, "scenarios/alpha.md")
		require.ErrorContains(t, err, "缺 frontmatter")
	})

	t.Run("frontmatter 不是合法 YAML 时指出文件", func(t *testing.T) {
		fsys := fstest.MapFS{"scenarios/alpha.md": &fstest.MapFile{Data: []byte("---\nnot: [valid\n---\n\n正文\n")}}
		_, err := builtin.ParseScenarios(fsys)
		require.ErrorContains(t, err, "scenarios/alpha.md")
		require.ErrorContains(t, err, "frontmatter")
	})
}

// 场景的 code 取文件名（去 .md），按 code 升序返回。
func TestParseScenarios_HappyPathSortsByCode(t *testing.T) {
	fsys := fstest.MapFS{
		"scenarios/beta.md":  &fstest.MapFile{Data: frontmatterBody("name: 乙\ndescription: 说明乙")},
		"scenarios/alpha.md": &fstest.MapFile{Data: frontmatterBody("name: 甲\ndescription: 说明甲")},
	}
	scenarios, err := builtin.ParseScenarios(fsys)
	require.NoError(t, err)
	require.Len(t, scenarios, 2)
	assert.Equal(t, "alpha", scenarios[0].Code)
	assert.Equal(t, "甲", scenarios[0].Name)
	assert.Equal(t, "说明甲", scenarios[0].Description)
	assert.Equal(t, "beta", scenarios[1].Code)
}
