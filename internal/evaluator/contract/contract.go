// Package contract 承载判定契约：复现通道语义与 evaluator.parseVerdict 依赖的判定 JSON 形状。
// 契约与解析代码同处一棵目录、同改同测，不属于可自定义的章程；具体配方形状（如 steps、
// http）的证据判读条目由 repro.Registry 随注册形状动态拼入（Render），核心契约本身保持领域中立。
package contract

import (
	_ "embed"
	"strings"

	"github.com/V3teran/liusha/internal/repro"
)

const evidencePlaceholder = "{{REPRO_EVIDENCE}}"

// Text 是领域中立的契约正文（具体配方形状的证据条目由 Render 填入）。
//
//go:embed contract.md
var Text string

// Render 拼装完整的评估者契约：把当前已注册配方形状的自描述证据判读条目填入正文。
// reg 为 nil 时按默认注册表（只含内置 steps）渲染。
func Render(reg *repro.Registry) string {
	return strings.Replace(Text, evidencePlaceholder, reg.EvidenceContracts(), 1)
}
