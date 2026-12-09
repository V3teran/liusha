// Package contract 承载监察者收尾与关闭复核的输出契约（monitor.parseReview 依赖的 JSON 形状）。契约与
// 解析代码同处一棵目录、同改同测，不属于可自定义的章程；独立成叶子包只为让展示方（api 配置页）
// 无需引入 monitor 的依赖树即可读取原文。监察者的常规监察经工具发布决策，没有输出契约。
package contract

import _ "embed"

// Text 是收尾与关闭复核的契约原文，复核时拼接在章程之后进入监察者的 system prompt。
//
//go:embed contract.md
var Text string
