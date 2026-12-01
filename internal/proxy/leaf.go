package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	// leafCacheSize 是缓存的站点证书数上限：一次测试涉及的主机远少于它；满了整体清空，之后访问的
	// 主机重签一张（毫秒级）——内存不随访问过的主机数无限增长。
	leafCacheSize = 4096
	// leafValidity 是站点证书的有效期：证书只在本进程内存里，进程活多久就按需重签，不必长；
	// 缓存里剩余不足 leafRenewBefore 的提前重签。
	leafValidity    = 7 * 24 * time.Hour
	leafRenewBefore = 24 * time.Hour
	// leafBackdate：起始时间往前留一小时，客户端时钟略慢时证书也已生效。
	leafBackdate = time.Hour
)

// leafIssuer 用根证书为客户端要访问的站点即时签发证书，按主机缓存。
//
// 所有站点证书共用一把 ECDSA P-256 密钥：密钥只在本进程内存里，与根证书私钥分开，签发一张
// 证书只需一次签名，不必每个主机生成一把密钥。
type leafIssuer struct {
	ca  CA
	key *ecdsa.PrivateKey
	now func() time.Time

	mu    sync.Mutex
	cache map[string]*tls.Certificate // 规范化的主机名 → 证书
}

func newLeafIssuer(ca CA) (*leafIssuer, error) {
	if ca.cert == nil || ca.key == nil {
		return nil, errors.New("根证书缺少证书或私钥，不能签发站点证书")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("生成站点证书密钥: %w", err)
	}
	return &leafIssuer{ca: ca, key: key, now: time.Now, cache: map[string]*tls.Certificate{}}, nil
}

// certificate 返回 host 的站点证书：host 可带端口、IPv6 方括号与末尾的点，按规范化后的主机名缓存。
// IP 写进 SAN 的 IP 地址，其余写进 DNS 名——客户端按访问时用的形式核对，写错一类即校验失败。
func (li *leafIssuer) certificate(host string) (*tls.Certificate, error) {
	host = normalizeCertHost(host)
	if host == "" {
		return nil, errors.New("没有可签发证书的主机名")
	}
	now := li.now()
	if cert := li.cached(host, now); cert != nil {
		return cert, nil
	}
	cert, err := li.issue(host, now)
	if err != nil {
		return nil, err
	}
	li.store(host, cert)
	return cert, nil
}

func (li *leafIssuer) cached(host string, now time.Time) *tls.Certificate {
	li.mu.Lock()
	defer li.mu.Unlock()
	cert, ok := li.cache[host]
	if !ok || now.Add(leafRenewBefore).After(cert.Leaf.NotAfter) {
		return nil
	}
	return cert
}

// store 放进缓存；满了先整体清空。并发签发同一主机时后到的覆盖先到的，两张都是有效证书。
func (li *leafIssuer) store(host string, cert *tls.Certificate) {
	li.mu.Lock()
	defer li.mu.Unlock()
	if _, ok := li.cache[host]; !ok && len(li.cache) >= leafCacheSize {
		clear(li.cache)
	}
	li.cache[host] = cert
}

func (li *leafIssuer) issue(host string, now time.Time) (*tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("生成站点证书序列号: %w", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: host, Organization: []string{"liusha"}},
		NotBefore:             now.Add(-leafBackdate),
		NotAfter:              now.Add(leafValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, li.ca.cert, &li.key.PublicKey, li.ca.key)
	if err != nil {
		return nil, fmt.Errorf("签发 %s 的站点证书: %w", host, err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("解析 %s 的站点证书: %w", host, err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: li.key, Leaf: leaf}, nil
}

// normalizeCertHost 去端口、IPv6 方括号与末尾的点，主机名转小写。
func normalizeCertHost(host string) string {
	host = strings.TrimSpace(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	return strings.ToLower(host)
}
