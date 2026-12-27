package builtin

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ParseApprovalRules 的校验分支（出厂 YAML 的把关）：YAML 语法错、code 重复、字段为空都拒绝。
func TestParseApprovalRulesRejectsBadContent(t *testing.T) {
	yaml := func(body string) []byte { return []byte(body) }

	_, err := ParseApprovalRules(yaml("not: [valid"))
	require.Error(t, err, "YAML 语法错")

	fields := "  name: 甲\n  description: 描述\n  triggers:\n    - tool: command_run\n      conditions:\n        - field: command\n          match: contains\n          values: [\"x\"]"
	_, err = ParseApprovalRules(yaml("- code: dup\n" + fields + "\n- code: dup\n" + fields))
	require.ErrorContains(t, err, "重复")

	_, err = ParseApprovalRules(yaml("- code: a\n  name: \"\"\n  description: 描述\n  triggers: []"))
	require.Error(t, err, "名称为空")

	_, err = ParseApprovalRules(yaml("- code: a\n  name: 甲\n  description: \"\"\n  triggers: []"))
	require.Error(t, err, "说明为空")

	_, err = ParseApprovalRules(yaml("- code: a\n  name: 甲\n  description: 描述\n  triggers: []"))
	require.Error(t, err, "触发条件为空")

	_, err = ParseApprovalRules(yaml("- code: \"\"\n  name: 甲\n  description: 描述\n  triggers: []"))
	require.Error(t, err, "code 为空")

	happy := "- code: rm-dirs\n  name: 删目录\n  description: 删除目录\n  triggers:\n    - tool: command_run\n      conditions:\n        - field: command\n          match: contains\n          values: [\"rm -rf\"]"
	rules, err := ParseApprovalRules(yaml(happy))
	require.NoError(t, err, "字段齐全应通过")
	require.Len(t, rules, 1)
	assert.Equal(t, "rm-dirs", rules[0].Code)

	// 全空白输入解析为空规则集（不报错）。
	empty, err := ParseApprovalRules([]byte(strings.Repeat("\n", 2)))
	require.NoError(t, err)
	assert.Empty(t, empty)
}
