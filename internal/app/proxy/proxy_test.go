package proxy

import (
	"context"
	"errors"
	"testing"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/settingstore"
)

// 上报的代理地址：显式配置优先；监听全部网卡时只给端口，监听具体地址时原样给出。
func TestPublicAddr(t *testing.T) {
	cases := []struct {
		listen, public, want string
	}{
		{"0.0.0.0:8588", "", ":8588"},
		{"[::]:8588", "", ":8588"},
		{":8588", "", ":8588"},
		{"127.0.0.1:8588", "", "127.0.0.1:8588"},
		{"192.168.1.5:8588", "", "192.168.1.5:8588"},
		{"0.0.0.0:8588", ":58588", ":58588"},
		{"0.0.0.0:8588", "proxy.example.com:58588", "proxy.example.com:58588"},
	}
	for _, c := range cases {
		got := publicAddr(config.ProxyConfig{ListenAddr: c.listen, PublicAddr: c.public})
		if got != c.want {
			t.Errorf("listen=%q public=%q：got %q，want %q", c.listen, c.public, got, c.want)
		}
	}
}

// fakeFilterSource 按脚本交还 proxy_filter 组的生效值。
type fakeFilterSource struct {
	settings settingstore.ProxyFilterSettings
	err      error
}

func (f fakeFilterSource) ProxyFilter(context.Context) (settingstore.ProxyFilterSettings, error) {
	return f.settings, f.err
}

// 热换时重读失败：保留正在生效的过滤链，不换回部署默认——自定义白名单比部署默认窄时，
// 换回默认会让此前排除的主机流量进入采集。
func TestReloadFilter_ReadFailureKeepsCurrentChain(t *testing.T) {
	swapped := false
	reloadFilter(context.Background(), fakeFilterSource{err: errors.New("db down")}, config.ProxyConfig{},
		func(config.ProxyConfig) { swapped = true }, zerolog.Nop())
	if swapped {
		t.Fatal("重读失败不应换链")
	}

	var got config.ProxyConfig
	reloadFilter(context.Background(), fakeFilterSource{settings: settingstore.ProxyFilterSettings{AllowHosts: []string{"a.test"}}},
		config.ProxyConfig{ListenAddr: ":8588"}, func(c config.ProxyConfig) { got = c }, zerolog.Nop())
	if len(got.AllowHosts) != 1 || got.AllowHosts[0] != "a.test" || got.ListenAddr != ":8588" {
		t.Fatalf("重读成功应以生效值换链并保留基础设施字段，得 %+v", got)
	}
}
