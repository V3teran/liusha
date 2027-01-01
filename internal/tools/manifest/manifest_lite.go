//go:build toolslite

package manifest

// liteBuild 报告这份程序是否按精简档构建（只给测试自证用，见 manifest_test.go）。
const liteBuild = true

// builtinTools 返回工具清单的精简档子集（只含带 lite 标记的工具）。
//
// 精简档是测评用的精简镜像：同一个程序带上 toolslite 标签构建，装进只装了精简工具的镜像
// （deployments/sandbox-lite）。清单子集让沙盒的探测名单、控制台的工具页与智能体提示词里的
// 工具目录都只列镜像里真有的工具。
func builtinTools(m *ToolManifest) (*ToolManifest, error) { return liteSubset(m) }
