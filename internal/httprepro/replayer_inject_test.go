package httprepro

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/V3teran/liusha/internal/credential"
)

// 注入身份选择：持久身份优先于自动会话快照——HGetAll 返回序任意，盲取 [0]
// 曾把 security 停在 impossible 的任务临时会话注入复放，全部假设打到修复版
// 难度整体证伪。
func TestInjectSessionContext_PrefersDurableIdentity(t *testing.T) {
	// 故意按"自动快照在前"排列（模拟 HGetAll 任意序的不利情况）
	r := NewReplayer(http.DefaultClient).WithCredentials(&stubCredProvider{identities: []credential.Identity{
		{
			Username: "task:t1:session",
			Credentials: []credential.Credential{
				{Type: credential.TypeHeaders, Key: "Cookie", Value: "PHPSESSID=auto; security=impossible"},
			},
		},
		{
			Username: "admin_low",
			Credentials: []credential.Credential{
				{Type: credential.TypeHeaders, Key: "Cookie", Value: "PHPSESSID=durable; security=low"},
			},
		},
	}}, "t.local:8080")

	recipe := json.RawMessage(`{"request":{"method":"GET","url":"http://t.local:8080/xss_r/?name=p"},"baseline":null}`)
	out := r.injectSessionContext(context.Background(), recipe)

	var rc struct {
		Request struct {
			Headers map[string]string `json:"headers"`
		} `json:"request"`
	}
	if err := json.Unmarshal(out, &rc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := rc.Request.Headers["cookie"]
	if got != "PHPSESSID=durable; security=low" {
		t.Fatalf("应注入持久身份的凭据，got: %q", got)
	}
}

// 无持久身份时自动快照兜底；配方自带的 cookie 键不被覆盖。
func TestInjectSessionContext_FallbackAndExplicitWin(t *testing.T) {
	r := NewReplayer(http.DefaultClient).WithCredentials(&stubCredProvider{identities: []credential.Identity{
		{Username: "task:t1:session", Credentials: []credential.Credential{
			{Type: credential.TypeHeaders, Key: "Cookie", Value: "PHPSESSID=auto; security=low"},
		}},
	}}, "t.local:8080")

	// 无自带 cookie：快照兜底
	out := r.injectSessionContext(context.Background(), json.RawMessage(`{"request":{"method":"GET","url":"http://t.local:8080/x"}}`))
	var rc struct {
		Request struct {
			Headers map[string]string `json:"headers"`
		} `json:"request"`
	}
	if err := json.Unmarshal(out, &rc); err != nil || rc.Request.Headers["cookie"] != "PHPSESSID=auto; security=low" {
		t.Fatalf("无持久身份应回落自动快照: %v %q", err, rc.Request.Headers["cookie"])
	}

	// 配方自带 cookie：不覆盖
	out2 := r.injectSessionContext(context.Background(), json.RawMessage(`{"request":{"method":"GET","url":"http://t.local:8080/x","headers":{"cookie":"PHPSESSID=mine; security=low"}}}`))
	var rc2 struct {
		Request struct {
			Headers map[string]string `json:"headers"`
		} `json:"request"`
	}
	if err := json.Unmarshal(out2, &rc2); err != nil || rc2.Request.Headers["cookie"] != "PHPSESSID=mine; security=low" {
		t.Fatalf("配方自带 cookie 优先: %v %q", err, rc2.Request.Headers["cookie"])
	}
}

type stubCredProvider struct{ identities []credential.Identity }

func (p *stubCredProvider) GetIdentitiesByHost(context.Context, string) ([]credential.Identity, error) {
	return p.identities, nil
}

func (p *stubCredProvider) SaveIdentities(_ context.Context, _ string, _ []credential.Identity) error {
	return nil
}

func (p *stubCredProvider) DeleteIdentity(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}

func (p *stubCredProvider) ListHosts(_ context.Context) ([]credential.HostSummary, error) {
	return nil, nil
}

// 凭据只给目标主机：配方里的请求是模型写的，URL 可能指向别的主机（外部资源、第三方回调）。
// 目标主机的会话头注入到那里就是把登录态交给了别人。
func TestInjectSessionContext_OnlyTargetHost(t *testing.T) {
	r := NewReplayer(http.DefaultClient).WithCredentials(&stubCredProvider{identities: []credential.Identity{
		{Username: "admin", Credentials: []credential.Credential{
			{Type: credential.TypeHeaders, Key: "Cookie", Value: "PHPSESSID=secret"},
		}},
	}}, "t.local:8080")

	recipe := json.RawMessage(`{"request":{"method":"GET","url":"http://other.example:8080/x"},` +
		`"baseline":{"method":"GET","url":"http://T.local:8080/y"}}`)
	out := r.injectSessionContext(context.Background(), recipe)

	var rc struct {
		Request  struct{ Headers map[string]string } `json:"request"`
		Baseline struct{ Headers map[string]string } `json:"baseline"`
	}
	if err := json.Unmarshal(out, &rc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rc.Request.Headers["cookie"] != "" {
		t.Fatalf("别的主机不应拿到目标的会话头，得 %q", rc.Request.Headers["cookie"])
	}
	if rc.Baseline.Headers["cookie"] != "PHPSESSID=secret" {
		t.Fatalf("目标主机（大小写不同）应注入，得 %q", rc.Baseline.Headers["cookie"])
	}
	// 端口不同即不同主机（与凭证库的键同一口径）
	out = r.injectSessionContext(context.Background(), json.RawMessage(`{"request":{"method":"GET","url":"http://t.local:9090/x"}}`))
	if err := json.Unmarshal(out, &rc); err != nil || rc.Request.Headers["cookie"] != "" {
		t.Fatalf("端口不同不应注入: %v %q", err, rc.Request.Headers["cookie"])
	}
}

func TestReplaceSessionHeaders_OnlyTargetHost(t *testing.T) {
	recipe := json.RawMessage(`{"request":{"method":"GET","url":"http://other.example/x","headers":{"X-A":"1"}}}`)
	out := replaceSessionHeaders(recipe, map[string]string{"cookie": "PHPSESSID=fresh"}, "t.local")
	if string(out) != string(recipe) {
		t.Fatalf("别的主机的请求不应被换上会话头，得 %s", out)
	}
}

// 配方显式带的会话头优先，不分大小写：模型写的是 Cookie（首字母大写），池里的会话只能补缺。
// 此前按原样查键，查不到就把池里的会话另加成一个只差大小写的键，发请求时谁生效看 map 的遍历顺序。
func TestInjectSessionContext_ExplicitHeaderWinsRegardlessOfCase(t *testing.T) {
	r := NewReplayer(http.DefaultClient).WithCredentials(&stubCredProvider{identities: []credential.Identity{{
		Username:    "admin",
		Credentials: []credential.Credential{{Type: credential.TypeHeaders, Key: "Cookie", Value: "PHPSESSID=durable"}},
	}}}, "t.local:8080")

	out := r.injectSessionContext(context.Background(), json.RawMessage(
		`{"request":{"method":"GET","url":"http://t.local:8080/admin","headers":{"Cookie":"PHPSESSID=low-privilege","Authorization":"Bearer mine"}}}`))

	var rc struct {
		Request struct {
			Headers map[string]string `json:"headers"`
		} `json:"request"`
	}
	if err := json.Unmarshal(out, &rc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(rc.Request.Headers) != 2 || rc.Request.Headers["Cookie"] != "PHPSESSID=low-privilege" || rc.Request.Headers["Authorization"] != "Bearer mine" {
		t.Fatalf("配方显式带的会话头原样保留、不被池里的身份顶掉: %v", rc.Request.Headers)
	}
}
