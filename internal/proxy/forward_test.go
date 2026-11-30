package proxy

import "testing"

// Accept-Encoding 只留快照解得开的编码，保留各项的 q 值与写法；全都解不开时只要 identity。
func TestSnapshotDecodableEncodings(t *testing.T) {
	cases := map[string]string{
		"gzip, deflate, br, zstd":           "gzip, deflate, br",
		"br;q=1.0, zstd;q=0.9, GZIP;q=0.5":  "br;q=1.0, GZIP;q=0.5",
		"zstd":                              "identity",
		"compress, *;q=0.1":                 "identity",
		"identity":                          "identity",
		" gzip ,  x-unknown , deflate;q=0 ": "gzip, deflate;q=0",
	}
	for in, want := range cases {
		if got := snapshotDecodableEncodings(in); got != want {
			t.Errorf("%q → %q，期望 %q", in, got, want)
		}
	}
}

// URL 里的主机去掉协议的缺省端口，与客户端的写法一致；其余端口保留。
func TestURLHost(t *testing.T) {
	cases := []struct{ scheme, authority, want string }{
		{"https", "example.test:443", "example.test"},
		{"http", "example.test:80", "example.test"},
		{"https", "example.test:8443", "example.test:8443"},
		{"http", "example.test:443", "example.test:443"},
		{"https", "[::1]:443", "[::1]"},
		{"https", "[::1]:8443", "[::1]:8443"},
	}
	for _, c := range cases {
		if got := urlHost(c.scheme, c.authority); got != c.want {
			t.Errorf("urlHost(%q, %q) = %q，期望 %q", c.scheme, c.authority, got, c.want)
		}
	}
}
