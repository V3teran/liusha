package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/sandbox"
)

// ─── browser_drive ─────────────────────────────────────────────────────────────

// browserDriveSchema 与沙箱内 browser-use CLI 的原子子命令一一对应（open/state/click/...）。
// 驱动方式：open 打开页面 → state 取带元素编号的 DOM → click/input 按编号操作 → state 复查。
//
// 【设计备忘·登录态导出（缓做）】浏览器登录态导出进 credential store 时，
// 凭证形态与数量均不定：cookie → headers 位置的 Cookie 头；localStorage/sessionStorage
// token → 其真实使用位置（如 Authorization 头 → headers 位置）；URL 签名参数 → query
// 位置——必须按 store 的 headers/query/body 三位置完整导出，不能只导 cookie。
// 实施需给沙箱镜像 browser-use CLI 加导出子命令并重建镜像；先验证 http_request
// 凭证自动注入（用户预录入路径）能否独立打通登录链路，再决定是否上马。
var browserDriveSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["open", "state", "click", "input", "type", "select", "hover", "dblclick", "rightclick", "scroll", "back", "keys", "wait", "eval", "get", "screenshot"],
      "description": "原子操作。典型循环：open 打开 → state 取带编号的 DOM 快照 → click/input 按编号交互 → state 复查"
    },
    "url":         {"type": "string", "description": "action=open 时的目标 URL"},
    "index":       {"type": "integer", "description": "元素编号（来自 state 输出），click/input/select/hover/dblclick/rightclick 用"},
    "x":           {"type": "integer", "description": "click 的像素坐标（可选，替代 index）"},
    "y":           {"type": "integer", "description": "click 的像素坐标（可选，替代 index）"},
    "text":        {"type": "string", "description": "input/type 的文本、wait 的 selector/text 条件值"},
    "by":          {"type": "string", "enum": ["selector", "text"], "description": "wait 的条件类型（默认 text）"},
    "timeout_ms":  {"type": "integer", "description": "wait 的超时毫秒（默认 5000）"},
    "keys":        {"type": "string", "description": "action=keys 时按的键（如 Enter、Tab）"},
    "direction":   {"type": "string", "enum": ["up", "down", "left", "right"], "description": "scroll 方向（默认 down）"},
    "amount":      {"type": "integer", "description": "scroll 像素量（默认 500）"},
    "js":          {"type": "string", "description": "action=eval 时执行的 JS 表达式"},
    "get":         {"type": "string", "enum": ["html", "title"], "description": "action=get 取页面内容"},
    "identity":    {"type": "string", "description": "账号身份（独立 cookie jar/chromium），不填用默认"}
  },
  "required": ["action"]
}`)

type browserDriveTool struct {
	registry.BaseTool
	deps Deps
}

func newBrowserDriveTool(deps Deps, timeout time.Duration) *browserDriveTool {
	t := &browserDriveTool{deps: deps}
	t.SetTimeout(timeout)
	return t
}

func (t *browserDriveTool) Name() string { return BrowserDrive }
func (t *browserDriveTool) ShortDesc() string {
	return "用真实浏览器操作目标页面（原子操作）"
}
func (t *browserDriveTool) Desc() string {
	return "用真实 chromium 浏览器操作目标页面（open → state 取带编号 DOM → click/input → state 复查；可 eval JS/get html）。" +
		"【使用时机——仅以下场景才用浏览器】① 漏洞本体需要 JS 执行才成立（DOM XSS、原型链污染）；" +
		"② 目标是 SPA/强 JS 渲染，纯请求看不到内容；③ 需要真实点击/交互触发（按钮触发的存储 XSS 等）。" +
		"纯请求级操作（发请求/改参数/重放/fuzz/普通表单登录）一律用 http_request——更快、可并发、可精确重放。" +
		"浏览器慢、重、易碎（daemon 依赖），非必要不使用。"
}
func (t *browserDriveTool) Schema() json.RawMessage { return browserDriveSchema }

// shellQuote 把一个参数按 POSIX sh 的规则包成单引号串：单引号里一切都是字面——换行、$、反引号都
// 不展开；参数里自己的单引号写成 '\”（关引号、转义的单引号、再开引号）。
//
// 不能用 fmt 的 %q：那是 Go 字符串字面量的转义，sh 只认其中一小部分。双引号里的 $ 与反引号照样
// 展开（模型写的 JS 里的 `$('.x')`、模板字符串会被沙盒的 shell 当成变量或命令替换执行），\n 到了
// 命令行是反斜杠加 n 两个字符（多行 JS、多行输入文本到达浏览器时已经不是原来的样子）。
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellJoin 把子命令参数逐个 shell 引号包裹后拼接（参数按字面到达浏览器的命令行，不会被
// 沙盒的 shell 展开或断词）。
func shellJoin(parts ...string) string {
	quoted := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		quoted = append(quoted, shellQuote(p))
	}
	return strings.Join(quoted, " ")
}

// browserCmdArgs 是 browser_drive 的参数（字段与沙盒浏览器服务的子命令约定对应）。
type browserCmdArgs struct {
	Action    string `json:"action"`
	URL       string `json:"url"`
	Index     *int   `json:"index"`
	X         *int   `json:"x"`
	Y         *int   `json:"y"`
	Text      string `json:"text"`
	By        string `json:"by"`
	TimeoutMs int    `json:"timeout_ms"`
	Keys      string `json:"keys"`
	Direction string `json:"direction"`
	Amount    *int   `json:"amount"`
	JS        string `json:"js"`
	Get       string `json:"get"`
	Identity  string `json:"identity"`

	TimeoutSeconds int `json:"timeout_seconds"`
}

func (t *browserDriveTool) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	// 1. 解析并验证参数
	var a browserCmdArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return registry.ToolResult{Error: "browser_drive: 解析参数失败: " + err.Error()}, nil
	}
	if errMsg := validateBrowserArgs(&a); errMsg != nil {
		return registry.ToolResult{Error: *errMsg}, nil
	}

	// 2. 构建浏览器命令
	command, err := t.buildBrowserCommand(ctx, &a)
	if err != nil {
		return registry.ToolResult{Error: err.Error()}, nil
	}

	// 3. 执行浏览器命令
	res, err := t.executeBrowserCommand(ctx, command, a.TimeoutSeconds)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("browser_drive: 沙箱执行失败: %v", err)}, nil
	}

	// 4. 尝试修复退化的浏览器 daemon
	res, unrecovered := t.tryHealBrowserDaemon(ctx, &a, command, res)

	// 5. 格式化输出
	output := formatBrowserOutput(res, a.TimeoutSeconds)

	// 6. 构建并返回结果
	return buildBrowserResult(output, res.TimedOut || unrecovered), nil
}

// buildArgParts 按子命令拼接 argv 参数段；参数缺失返回 errMsg（非空即拒绝执行）。
func (a *browserCmdArgs) buildArgParts() (string, string) {
	itoa := func(p *int) string {
		if p == nil {
			return ""
		}
		return strconv.Itoa(*p)
	}
	switch a.Action {
	case "open":
		if a.URL == "" {
			return "", "browser_drive: open 需要 url"
		}
		return shellJoin(a.URL), ""
	case "state", "back", "screenshot":
		// 无参数
	case "click":
		switch {
		case a.X != nil && a.Y != nil:
			return shellJoin(strconv.Itoa(*a.X), strconv.Itoa(*a.Y)), ""
		case a.Index != nil:
			return shellJoin(strconv.Itoa(*a.Index)), ""
		default:
			return "", "browser_drive: click 需要 index（或 x+y 坐标）"
		}
	case "input", "select":
		if a.Index == nil || a.Text == "" {
			return "", "browser_drive: " + a.Action + " 需要 index 和 text"
		}
		return shellJoin(strconv.Itoa(*a.Index), a.Text), ""
	case "type":
		if a.Text == "" {
			return "", "browser_drive: type 需要 text"
		}
		return shellJoin(a.Text), ""
	case "hover", "dblclick", "rightclick":
		if a.Index == nil {
			return "", "browser_drive: " + a.Action + " 需要 index"
		}
		return shellJoin(strconv.Itoa(*a.Index)), ""
	case "scroll":
		dir := a.Direction
		if dir == "" {
			dir = "down"
		}
		return shellJoin(dir, itoa(a.Amount)), ""
	case "keys":
		if a.Keys == "" {
			return "", "browser_drive: keys 需要 keys（如 Enter）"
		}
		return shellJoin(a.Keys), ""
	case "wait":
		if a.Text == "" {
			return "", "browser_drive: wait 需要 text（selector 或 text 条件值）"
		}
		by := a.By
		if by == "" {
			by = "text"
		}
		tm := a.TimeoutMs
		if tm <= 0 {
			tm = 5000
		}
		return shellJoin(by, a.Text, "--timeout-ms", strconv.Itoa(tm)), ""
	case "eval":
		if a.JS == "" {
			return "", "browser_drive: eval 需要 js 表达式"
		}
		return shellJoin(a.JS), ""
	case "get":
		g := a.Get
		if g == "" {
			g = "html"
		}
		return shellJoin(g), ""
	default:
		return "", "browser_drive: 未知 action " + a.Action
	}
	return "", ""
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(无输出)"
	}
	return s
}

// browserIdentity 把 agent 给的身份清洗为身份名（缺省 default）：非 [a-zA-Z0-9_-] 的字符换成
// -。身份名是沙盒里浏览器服务的端点文件名，且原样进 shell 命令。任务隔离由沙盒按命令所属任务
// 完成（同名身份在不同任务里是不同的浏览器），这里不拼任务前缀——agent 在 command_run 里手写
// IDENTITY=<身份名> 时与本工具指向同一个浏览器。
func browserIdentity(identity string) string {
	if identity == "" {
		return "default"
	}
	var b strings.Builder
	for _, r := range identity {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	return b.String()
}

// browserDegraded 识别 browser-use 库的退化态错误签名（watchdog 内部超时等），
// 与站点/操作无关——任何命令在退化 daemon 上都会产出该签名。
func browserDegraded(res sandbox.ExecResult) bool {
	return strings.Contains(res.Stdout, "watchdog") ||
		strings.Contains(res.Stderr, "watchdog") ||
		strings.Contains(res.Stdout, "Event handler drive_browser.browser")
}
