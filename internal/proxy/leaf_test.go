package proxy

import (
	"crypto/x509"
	"fmt"
	"net"
	"testing"
	"time"
)

func newTestIssuer(t *testing.T) (*leafIssuer, *x509.CertPool) {
	t.Helper()
	ca, _, err := EnsureCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	li, err := newLeafIssuer(ca)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca.PEM)
	return li, roots
}

// IP 写进 SAN 的 IP 地址、域名写进 DNS 名，各自按访问时的形式校验通过；带端口、方括号、
// 大小写与末尾点的写法规范化后命中同一张证书。
func TestLeafIssuer_SANMatchesHostKind(t *testing.T) {
	li, roots := newTestIssuer(t)
	cases := []struct{ in, verifyName string }{
		{"Example.TEST.", "example.test"},
		{"127.0.0.1:8443", "127.0.0.1"},
		{"[::1]:443", "::1"},
	}
	for _, c := range cases {
		cert, err := li.certificate(c.in)
		if err != nil {
			t.Fatalf("%s：%v", c.in, err)
		}
		if _, err := cert.Leaf.Verify(x509.VerifyOptions{DNSName: c.verifyName, Roots: roots}); err != nil {
			t.Fatalf("%s：站点证书应对 %s 校验通过: %v", c.in, c.verifyName, err)
		}
		isIP := net.ParseIP(c.verifyName) != nil
		if isIP != (len(cert.Leaf.IPAddresses) == 1) || isIP == (len(cert.Leaf.DNSNames) == 1) {
			t.Fatalf("%s：SAN 类别错：IP=%v DNS=%v", c.in, cert.Leaf.IPAddresses, cert.Leaf.DNSNames)
		}
		if len(cert.Leaf.ExtKeyUsage) != 1 || cert.Leaf.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
			t.Fatalf("%s：应只用于服务器认证", c.in)
		}
	}
}

// 同一主机命中缓存；剩余有效期不足一天时重签。
func TestLeafIssuer_CachesAndRenewsNearExpiry(t *testing.T) {
	li, _ := newTestIssuer(t)
	start := time.Now()
	li.now = func() time.Time { return start }
	first, _ := li.certificate("a.test")
	if again, _ := li.certificate("a.test:443"); again != first {
		t.Fatal("同一主机应命中缓存")
	}
	li.now = func() time.Time { return start.Add(leafValidity - leafRenewBefore + time.Minute) }
	renewed, _ := li.certificate("a.test")
	if renewed == first || !renewed.Leaf.NotAfter.After(first.Leaf.NotAfter) {
		t.Fatal("快到期的证书应重签")
	}
}

// 缓存有上限：满了整体清空，不随访问过的主机数无限增长。
func TestLeafIssuer_CacheBounded(t *testing.T) {
	li, _ := newTestIssuer(t)
	cert, _ := li.certificate("seed.test")
	for i := 0; i < leafCacheSize+10; i++ {
		li.store(fmt.Sprintf("h%d.test", i), cert)
	}
	if n := len(li.cache); n > leafCacheSize {
		t.Fatalf("缓存应不超过 %d 条，得 %d", leafCacheSize, n)
	}
	if _, ok := li.cache[fmt.Sprintf("h%d.test", leafCacheSize+9)]; !ok {
		t.Fatal("最新放入的证书应在缓存里")
	}
}
