package tools

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/builtin"
	"github.com/V3teran/liusha/internal/registry"
)

// 出厂审批规则对照工具目录写得对：工具与参数都在目录里，正则写得对，「是」的值在取值里。规则
// 同步进库之后经界面修改时走同一个校验，这里先替出厂内容守住。
func TestBuiltinApprovalRulesNormalize(t *testing.T) {
	rules := builtin.ApprovalRules()
	require.NotEmpty(t, rules)
	for _, r := range rules {
		d, err := approval.RuleDraft{Name: r.Name, Description: r.Description, Triggers: r.Triggers, Enabled: r.Enabled}.
			Normalize(OperationCatalog())
		require.NoError(t, err, r.Code)
		assert.Equal(t, r.Triggers, d.Triggers, "%s：出厂内容已是归一后的写法（同步按原文比哈希）", r.Code)
	}
	var total []approval.Rule
	for _, r := range rules {
		total = append(total, approval.Rule{Name: r.Name, Description: r.Description, Enabled: r.Enabled})
	}
	assert.NoError(t, approval.CheckRulesTotal(total, approval.RuleDraft{}), "启用的出厂规则合计不超上限")
}

// builtinRule 按 code 取出厂规则（不存在即失败）。
func builtinRule(t *testing.T, code string) approval.Rule {
	t.Helper()
	for _, r := range builtin.ApprovalRules() {
		if r.Code == code {
			return approval.Rule{Code: r.Code, Name: r.Name, Triggers: r.Triggers, Enabled: r.Enabled}
		}
	}
	t.Fatalf("没有出厂规则 %s", code)
	return approval.Rule{}
}

// commandOps 用真实的 command_run 整理出一条命令的操作。
func commandOps(t *testing.T, cmd string) []registry.Operation {
	t.Helper()
	args, err := json.Marshal(map[string]any{"command": cmd, "timeout_seconds": 30})
	require.NoError(t, err)
	ops, err := (&commandRunTool{}).Operations(args)
	require.NoError(t, err)
	return ops
}

// httpOps 用真实的 http_request 整理出一次请求的操作。
func httpOps(t *testing.T, args map[string]any) []registry.Operation {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	ops, err := newHTTPRequestTool(Deps{}).Operations(raw)
	require.NoError(t, err)
	return ops
}

func matchesAny(r approval.Rule, ops []registry.Operation) bool {
	for _, op := range ops {
		if _, ok := r.Match(op); ok {
			return true
		}
	}
	return false
}

// 每条出厂规则该拦什么、不该拦什么：只拦做了就难以挽回的，日常的读写、探测、利用不拦。
func TestBuiltinApprovalRulesMatch(t *testing.T) {
	cases := []struct {
		code  string
		match []string // command_run 的命令：必须拦
		pass  []string // command_run 的命令：不能拦
	}{
		{
			code: "delete-system-dirs",
			match: []string{
				"rm -rf /", "rm -rf /*", "sudo rm -rf --no-preserve-root /", "rm -rf ~", "rm -rf ~/",
				"rm -rf $HOME", "rm -r /etc/nginx", "rm -fr /usr/local",
			},
			pass: []string{"rm -rf /tmp/x", "rm -rf ./out", `rm -rf "$OUTPUT_DIR"/scan`, "rm -f /tmp/a.txt", "ls -la /"},
		},
		{
			code:  "wipe-disks",
			match: []string{"mkfs.ext4 /dev/sdb", "dd if=/dev/zero of=/dev/sda bs=1M", "shred -n 3 /dev/sda", "cat x > /dev/sda"},
			pass:  []string{"dd if=a of=out.img"},
		},
		{
			code:  "power-off",
			match: []string{"shutdown -h now", "sudo reboot", "echo hi && poweroff", "systemctl reboot", "init 0"},
			pass:  []string{"grep reboot /var/log/syslog", "cat shutdown.txt"},
		},
		{
			code:  "kill-everything",
			match: []string{"kill -9 -1", ":(){ :|:& };:"},
			pass:  []string{"kill -9 1234"},
		},
		{
			code:  "flush-firewall",
			match: []string{"iptables -F", "iptables -t nat -F", "nft flush ruleset", "ufw disable"},
			pass:  []string{"iptables -L"},
		},
		{
			code:  "stop-services",
			match: []string{"systemctl stop nginx", "service mysql stop"},
			pass:  []string{"systemctl status nginx"},
		},
		{
			code:  "destroy-data",
			match: []string{`mysql -e "DROP TABLE users"`, "psql -c 'TRUNCATE TABLE logs'", "redis-cli FLUSHALL"},
			pass:  []string{`mysql -e "SELECT * FROM users"`, `curl "http://127.0.0.1/?id=' OR 1=1--"`},
		},
		{
			code:  "flood",
			match: []string{"hping3 --flood -S 10.0.0.1", "slowhttptest -c 1000 -H -u http://127.0.0.1/"},
			pass:  []string{"nmap -sS 10.0.0.1"},
		},
	}
	for _, tc := range cases {
		r := builtinRule(t, tc.code)
		assert.True(t, r.Enabled, "%s 出厂启用", tc.code)
		for _, cmd := range tc.match {
			assert.True(t, matchesAny(r, commandOps(t, cmd)), "%s 应拦下：%s", tc.code, cmd)
		}
		for _, cmd := range tc.pass {
			assert.False(t, matchesAny(r, commandOps(t, cmd)), "%s 不应拦下：%s", tc.code, cmd)
		}
	}

	// 删库删表对任意工具、任意参数都作数：请求正文里编码过的写法解开之后照样拦下
	destroy := builtinRule(t, "destroy-data")
	assert.True(t, matchesAny(destroy, httpOps(t, map[string]any{
		"url": "http://127.0.0.1/q", "method": "POST", "body": "q=1;DROP%20TABLE%20users",
	})), "请求正文里的 DROP TABLE")
	assert.True(t, matchesAny(destroy, httpOps(t, map[string]any{
		"url": "http://127.0.0.1/q?x=1%253BTRUNCATE%2520TABLE%2520logs",
	})), "网址里编码了两遍的 TRUNCATE TABLE")
	assert.False(t, matchesAny(destroy, httpOps(t, map[string]any{
		"url": "http://127.0.0.1/q?id=1%27%20OR%201%3D1--",
	})), "普通注入探测不拦")
}

// 出厂即停用的规则：删除类请求。启用之后拦 DELETE 方法与删除类接口，不拦普通读取。
func TestBuiltinApprovalRuleDeleteRequests(t *testing.T) {
	r := builtinRule(t, "delete-requests")
	assert.False(t, r.Enabled, "出厂停用")
	assert.True(t, matchesAny(r, httpOps(t, map[string]any{"url": "http://127.0.0.1/api/users/1", "method": "delete"})))
	assert.True(t, matchesAny(r, httpOps(t, map[string]any{"url": "http://127.0.0.1/user/delete?id=1", "method": "POST"})))
	assert.True(t, matchesAny(r, httpOps(t, map[string]any{"url": "http://127.0.0.1/api/remove-user/1"})))
	assert.False(t, matchesAny(r, httpOps(t, map[string]any{"url": "http://127.0.0.1/api/users/1"})))
	assert.False(t, matchesAny(r, httpOps(t, map[string]any{"url": "http://127.0.0.1/api/users", "method": "POST"})))
}
