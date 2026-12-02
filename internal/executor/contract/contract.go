// Package contract 承载执行输出契约：executor.ParseOutput 依赖的终稿 JSON 形状、
// observation 分类与 repro 信封，以及系统收集交付物所依赖的 $OUTPUT_DIR 约定。
// 契约与解析代码同处一棵目录、同改同测，不属于可自定义的章程；具体配方形状（如 steps、
// http）的写法由 repro.Registry 随注册形状动态拼入（Render），核心契约本身保持领域中立。
package contract

import (
	_ "embed"
	"strings"

	"github.com/V3teran/liusha/internal/repro"
)

// Text 是领域中立的契约正文（不含各配方形状的具体写法）。
//
//go:embed contract.md
var Text string

// Render 拼装完整的执行者契约：核心正文 + 当前已注册配方形状的自描述契约。
// reg 为 nil 时按默认注册表（只含内置 steps）渲染。
func Render(reg *repro.Registry) string {
	shapes := reg.RecipeContracts()
	if shapes == "" {
		return Text
	}
	return strings.TrimRight(Text, "\n") + "\n\n" + shapes + "\n"
}
