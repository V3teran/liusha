package webfetch

import (
	"net/netip"
	"net/url"
	"testing"
)

// FuzzCheckURL：取网页的入口校验——只放行带主机的 http(s)、拒绝带用户信息的地址；
// 任何输入都不 panic（防 SSRF 的第一道门，放错一条就是拿着密钥去连任意地址）。
func FuzzCheckURL(f *testing.F) {
	f.Add("https://target.example.com/a?b=c")
	f.Add("http://127.0.0.1:8580/")
	f.Add("https://user:pass@target.example.com/")
	f.Add("file:///etc/passwd")
	f.Add("ftp://x.example.com")
	f.Add("https://")
	f.Add("://")
	f.Add("")
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := url.Parse(raw)
		if err != nil {
			return // 解不开的交给调用方的输入校验
		}
		err = checkURL(u)
		ok := err == nil
		want := (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
		if ok != want {
			t.Fatalf("checkURL(%q) = %v，应 %v（scheme=%q host=%q user=%v）",
				raw, err, want, u.Scheme, u.Hostname(), u.User)
		}
	})
}

// FuzzCheckLiteral：写成字面 IP 与 localhost 的主机由拨号前的直查拦下；域名交给拨号判定。
// 判定对任意主机串都不 panic。
func FuzzCheckLiteral(f *testing.F) {
	f.Add("http://10.0.0.1/")
	f.Add("http://localhost:5173/")
	f.Add("http://a.localhost/")
	f.Add("http://target.example.com/")
	f.Add("http://[::1]/")
	f.Add("http://0x7f.1/")
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := url.Parse(raw)
		if err != nil {
			return
		}
		// 全部视为公网：此处只验 localhost 硬拦与字面 IP 直查不 panic，私网判定在拨号时做。
		fetch := newFetcher(func(netip.Addr) bool { return true })
		_ = fetch.checkLiteral(u)
	})
}
