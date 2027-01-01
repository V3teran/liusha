//go:build !toolslite

package manifest

// liteBuild 报告这份程序是否按精简档构建（只给测试自证用，见 manifest_test.go）。
const liteBuild = false

// builtinTools 返回随程序发布的工具清单全集。全量镜像装的就是这一份。
//
// 另一份是精简档（见 manifest_lite.go）：由 toolslite 构建标签选出，测评用的精简镜像按它安装。
func builtinTools(m *ToolManifest) (*ToolManifest, error) { return m, nil }
