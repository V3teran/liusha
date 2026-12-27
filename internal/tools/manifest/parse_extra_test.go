package manifest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// YAML 语法错的清单被拒绝，错误带着解析环节的前缀。
func TestParse_RejectsBrokenYAML(t *testing.T) {
	_, err := Parse([]byte("tools: [unclosed"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "解析工具清单", "错误指明坏在解析环节")
}

// 不含任何工具的清单被拒绝：cli_tools 名单与 command_run 全靠它寻址，空目录是清单错误。
func TestParse_RejectsManifestWithoutTools(t *testing.T) {
	_, err := Parse([]byte("categories:\n  - code: recon\n    name: 侦察\n    order: 1\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "不含任何工具")
}

// Default 只解析一次（sync.OnceValue），且解析出的工具名都是可直接寻址的裸名字。
func TestDefault_ReturnsSameInstance(t *testing.T) {
	m1 := Default()
	m2 := Default()
	assert.Same(t, m1, m2, "进程内只解析一次")
	assert.NotEmpty(t, m1.Tools)
	for _, name := range m1.Names() {
		assert.Equal(t, strings.TrimSpace(name), name, "工具名不带首尾空白，寻址键不能有多余字符")
	}
}
