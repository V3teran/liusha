package ingestor

import (
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/proxy"
)

// 快照的完整 URL：scheme + 主机齐了才落完整形式；主机优先取带端口的 HostPort、退回 Host；
// 都没有只剩 URI。
func TestFullURL(t *testing.T) {
	cases := []struct {
		name           string
		scheme         string
		hostPort, host string
		want           string
	}{
		{"scheme+hostport", "https", "target.example.com:8443", "host.example.com", "https://target.example.com:8443/a?x=1"},
		{"缺scheme落协议相对", "", "target.example.com:8080", "", "//target.example.com:8080/a?x=1"},
		{"hostport空退host", "http", "", "target.example.com", "http://target.example.com/a?x=1"},
		{"只剩uri", "https", "", "", "/a?x=1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := fullURL(&proxy.TrafficSnapshot{
				Scheme:   c.scheme,
				HostPort: c.hostPort,
				Host:     c.host,
				URI:      "/a?x=1",
			})
			if got != c.want {
				t.Fatalf("得 %s，应 %s", got, c.want)
			}
		})
	}
}

// 消费者名派生自主机名与 pid：组内唯一（多副本同名会导致 pending 记账错乱），且非空。
func TestConsumerName(t *testing.T) {
	name := consumerName()
	if !strings.HasPrefix(name, "ingestor-") || strings.TrimSpace(name) == "ingestor-" {
		t.Fatalf("应形如 ingestor-<host>-<pid>，得 %q", name)
	}
}
