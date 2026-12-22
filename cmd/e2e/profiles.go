package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"

	"github.com/rs/zerolog"
)

// profile 描述一个 e2e 验收剧本：自然语言任务简报 + 验收门槛。
//
// brief 按运行者给出的靶机地址生成自然语言简报（含目标 URL/凭据/测试方向），整段 POST /conversations
// 喂给 agent LLM，由 LLM 自行识别 + 自主扫描；验收以探索图为断言（objective → action → result）。
type profile struct {
	name  string
	brief func(target string) string

	// 验收标准：图谱节点数量门槛（验证完整认知循环）
	acceptance AcceptanceCriteria

	// play 是自有流程的剧本（运行中要人介入的，如人工审批）：设了它就不走「下发简报 → 按节点数
	// 验收」，由它自己下发 brief、操作与断言，acceptance 不用。
	play func(ctx context.Context, target string, api taskAPI, logger *zerolog.Logger) error
}

// profiles 是 e2e 验收剧本集，CLI 参数直接写剧本名选择（如 xss / full）。
//
// - xss: 单一漏洞类型专项扫描
// - full: 综合开放性扫描
// - approval: 人工审批（拦下 → 停驻 → 决定唤醒 → 续跑收敛；批准、只驳回、连动作一起否决、驳回时另有安排各一遍）
var profiles = map[string]profile{
	// approval 有自己的流程（见 profile.play），简报由它每一遍下发时自己生成。
	"approval": {name: "approval", play: playApproval},

	// full 综合扫描：开放性 brief，不剧透漏洞类型/路径。
	// 压测 LLM 自主 recon 能力 + 多攻击面 spawn 决策。
	//
	// - MinObjectives=1: 单根 objective（根目标随任务创建、每任务唯一；
	//   派生目标（方向）由常规规划按要走的路线提出，数量随规划而定，这里只保底根目标那一个）
	// - MinActions=10: 综合扫描需要更多探索动作（recon + 多种利用方式）
	// - MinResults=3: 2026-10-02 按实测重标（LLM 判定晋升链全通后单轮实产 4 result；
	//   5 是晋升链断裂时代的拍脑袋值——refute 率高是质量闸门正常工作，不该用高阈值逼迫放水）
	"full": {
		name: "full",
		brief: func(target string) string {
			return "测试网站 " + target + "/login.php，账号 admin/password。**登录后立刻设 cookie `security=low`**（DVWA 默认 impossible 是修复版本，挖不到洞）。挖出尽可能多的漏洞，无类型限制。"
		},
		acceptance: AcceptanceCriteria{
			MinObjectives: 1,
			MinActions:    10,
			MinResults:    3,
		},
	},

	// xss XSS 漏洞专项：登录 → 设 security=low → 扫 XSS（reflected/stored/DOM）。
	//
	// - MinObjectives=1: "扫描 XSS 漏洞"这个目标
	// - MinActions=5: 至少执行 5 个动作（登录、设cookie、扫描表单、测试注入点、验证漏洞）
	// - MinResults=3: 至少发现 3 个确认的 XSS 漏洞
	"xss": {
		name: "xss",
		brief: func(target string) string {
			return "测试网站 " + target + "/login.php，账号 admin/password。**登录后立刻设 cookie `security=low`**（DVWA 默认 impossible 是修复版本，挖不到洞）。专注挖 XSS 漏洞。"
		},
		acceptance: AcceptanceCriteria{
			MinObjectives: 1,
			MinActions:    5,
			MinResults:    3,
		},
	},
}

// selectProfiles 解析 CLI args（剧本名，大小写不敏感），按参数顺序去重返回。
// 无参数 = 按字典序选中全部剧本（scripts/dev/e2e.sh 不带参即跑全套）。
// 未知剧本立即报错并列出可选项，避免静默忽略。
func selectProfiles(args []string) ([]profile, error) {
	if len(args) == 0 {
		names := knownProfileNames()
		all := make([]profile, len(names))
		for i, n := range names {
			all[i] = profiles[n]
		}
		return all, nil
	}

	selected := make([]profile, 0, len(args))
	seen := map[string]struct{}{}
	for _, a := range args {
		key := strings.ToLower(strings.TrimSpace(a))
		if key == "" {
			continue
		}
		p, ok := profiles[key]
		if !ok {
			return nil, fmt.Errorf("未知 profile %q（可选: %s）", key, strings.Join(knownProfileNames(), ", "))
		}
		if _, dup := seen[key]; !dup {
			seen[key] = struct{}{}
			selected = append(selected, p)
		}
	}
	return selected, nil
}

// knownProfileNames 返回全部剧本名（字典序）。
func knownProfileNames() []string {
	names := make([]string, 0, len(profiles))
	for k := range profiles {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// targetEnv 是靶机地址的环境变量：本地 DVWA 的根地址（如 http://192.168.1.5:34280）。
const targetEnv = "LIUSHA_E2E_TARGET"

// parseTarget 校验运行者给出的靶机地址：http(s) 的根地址，主机是 localhost 或回环 / 内网 IP。
// 剧本只对本地测试设施发起测试——没有默认值，也不接受公网地址或域名（域名的归属与解析
// 结果都不在运行者控制之内）。返回去掉末尾斜杠的地址。
func parseTarget(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("未设置 %s：给出本地靶机的根地址，如 http://192.168.1.5:34280", targetEnv)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%s=%q 不是 http(s) 地址", targetEnv, raw)
	}
	host := u.Hostname()
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || (!ip.IsLoopback() && !ip.IsPrivate()) {
			return "", errors.New(targetEnv + " 只接受 localhost 或回环 / 内网 IP：剧本只对本地靶机发起测试")
		}
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/"), nil
}
