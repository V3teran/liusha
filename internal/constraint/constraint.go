// Package constraint 定义约束：工作必须守在什么边界内、要注意什么。约束有两层——
//
//   - 通用约束（Standing）：对全部任务生效，按条目管理，编号 C<seq> 建立时分配、不复用；
//   - 批次约束：新建任务时为这一批写的一段文字（assignment.constraints）。
//
// 四个智能体都遵守约束，监察者否决违反约束的动作（引用编号或「批次约束」）。约束只陈述
// 要守的边界与注意点；「做之前要先经人批准」是审批规则（internal/approval），不是约束。
package constraint

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// 长度上限：约束拼进四个智能体的系统提示词，过长会挤占推理的上下文。与库表 CHECK 一致。
const (
	MaxStandingRunes = 500
	MaxBatchRunes    = 2000
)

// CodePrefix 是通用约束编号的前缀。
const CodePrefix = "C"

// Standing 是一条通用约束。
type Standing struct {
	ID        string    `json:"id"`
	Code      string    `json:"code"` // C<seq>
	Body      string    `json:"body"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ErrInvalid 标记约束内容不合法（接口层映射为 400）。
var ErrInvalid = errors.New("约束不合法")

// ErrNotFound 标记通用约束不存在（接口层映射为 404）。
var ErrNotFound = errors.New("通用约束不存在")

// NormalizeStanding 校验并归一一条通用约束的正文（去首尾空白）。
func NormalizeStanding(body string) (string, error) {
	body = strings.TrimSpace(body)
	switch {
	case body == "":
		return "", fmt.Errorf("%w：内容不能为空", ErrInvalid)
	case utf8.RuneCountInString(body) > MaxStandingRunes:
		return "", fmt.Errorf("%w：一条通用约束至多 %d 字", ErrInvalid, MaxStandingRunes)
	}
	return body, nil
}

// NormalizeBatch 校验并归一批次约束（去首尾空白；空 = 只遵守通用约束）。
func NormalizeBatch(text string) (string, error) {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > MaxBatchRunes {
		return "", fmt.Errorf("%w：批次约束至多 %d 字", ErrInvalid, MaxBatchRunes)
	}
	return text, nil
}

func codeOf(seq int64) string { return CodePrefix + strconv.FormatInt(seq, 10) }

// Render 把生效的约束渲染成拼在系统提示词末尾的块；没有任何约束时返回空串。只陈述数据：
// 遵守的要求写在各智能体的章程里。
func Render(standing []Standing, batch string) string {
	var b strings.Builder
	for _, c := range standing {
		if !c.Enabled {
			continue
		}
		if b.Len() == 0 {
			b.WriteString("通用约束：\n")
		}
		fmt.Fprintf(&b, "- %s：%s\n", c.Code, c.Body)
	}
	if batch = strings.TrimSpace(batch); batch != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("批次约束：\n")
		b.WriteString(batch)
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return ""
	}
	return "<constraints>\n" + b.String() + "</constraints>"
}

// Source 取当前生效的约束块（Render 的结果，没有约束时为空串）。智能体每次推理开始时调用，
// 约束改了从下一次推理起生效；取不到时推理不开始——宁可这一步不做，也不在不知道约束的情况下做。
type Source func(ctx context.Context) (string, error)

// Append 把取到的约束块拼在系统提示词末尾（src 为 nil 或没有约束时原样返回）。
func Append(ctx context.Context, prompt string, src Source) (string, error) {
	if src == nil {
		return prompt, nil
	}
	block, err := src(ctx)
	if err != nil {
		return "", fmt.Errorf("读取约束: %w", err)
	}
	if block == "" || prompt == "" {
		return prompt, nil
	}
	return prompt + "\n\n" + block, nil
}

// BatchCode 是监察者引用批次约束时用的编号。
const BatchCode = "批次约束"

// CitedIn 报告 code 是否指向渲染好的约束块（Render 的结果）里的一条约束：通用约束的编号，或
// BatchCode。只拿到约束块的一方（监察者）据此核对否决引用的约束真实存在——约束块的写法由
// 本包定，核对也在本包。
func CitedIn(block, code string) bool {
	switch code = strings.TrimSpace(code); code {
	case "":
		return false
	case BatchCode:
		return strings.Contains(block, "\n"+BatchCode+"：\n")
	default:
		return strings.Contains(block, "\n- "+code+"：")
	}
}

// Cites 报告 code 是否指向一条生效的约束（通用约束编号或 BatchCode）：监察者以违反约束
// 否决动作时必须引用一条真实存在的约束。
func Cites(standing []Standing, batch, code string) bool {
	code = strings.TrimSpace(code)
	if code == BatchCode {
		return strings.TrimSpace(batch) != ""
	}
	for _, c := range standing {
		if c.Enabled && c.Code == code {
			return true
		}
	}
	return false
}
