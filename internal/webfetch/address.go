package webfetch

import (
	"net/netip"
)

// 不属于公开网络的地址段（net/netip 的判定之外还要排除的）：共享地址空间、文档与测试网段、
// 基准测试网段、保留段，以及嵌着 IPv4 地址的 IPv6 过渡前缀（按嵌入的 IPv4 地址判定）。
var (
	nonPublicV4 = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("240.0.0.0/4"),
	}
	nonPublicV6 = []netip.Prefix{
		netip.MustParsePrefix("::/96"),         // 已废弃的 IPv4 兼容地址
		netip.MustParsePrefix("100::/64"),      // 丢弃前缀
		netip.MustParsePrefix("2001:db8::/32"), // 文档
		netip.MustParsePrefix("fec0::/10"),     // 已废弃的站点本地地址
	}
	// 嵌着 IPv4 地址的过渡前缀：转换网关会把流量送到嵌入的那个 IPv4 地址
	nat64 = []netip.Prefix{
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
	}
	sixToFour = netip.MustParsePrefix("2002::/16")
)

// Public 报告一个地址是否属于公开网络：回环、内网、链路本地、组播、未指定、保留与文档网段
// 都不算。IPv4 映射地址按 IPv4 判定；嵌着 IPv4 地址的 IPv6 过渡地址按嵌入的地址判定。
func Public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return false
	}
	if ip.Is4() {
		for _, p := range nonPublicV4 {
			if p.Contains(ip) {
				return false
			}
		}
		return true
	}
	for _, p := range nonPublicV6 {
		if p.Contains(ip) {
			return false
		}
	}
	b := ip.As16()
	for _, p := range nat64 {
		if p.Contains(ip) {
			return Public(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
		}
	}
	if sixToFour.Contains(ip) {
		return Public(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
	}
	return true
}
