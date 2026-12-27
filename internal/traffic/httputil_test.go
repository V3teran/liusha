package traffic

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

// truncate 只在超过上限时截断并返回副本：没超（含禁用）原样返回不复制，超了返回前 limit 字节
// 的副本——副本意味着改它不得动到调用方的底层数组。
func TestTruncate(t *testing.T) {
	src := []byte("abcdefgh")

	// 禁用截断（limit<=0）：原样返回，截断处 0。
	got, cut := truncate(src, 0)
	assert.Equal(t, 0, cut)
	assert.True(t, bytes.Equal(got, src))

	got, cut = truncate(src, -1)
	assert.Equal(t, 0, cut)
	assert.True(t, bytes.Equal(got, src))

	// 未超限：原样返回，截断处 0。
	got, cut = truncate(src, 8)
	assert.Equal(t, 0, cut)
	assert.True(t, bytes.Equal(got, src))
	got, cut = truncate(nil, 10)
	assert.Equal(t, 0, cut)
	assert.Nil(t, got)

	// 超限：截到 limit，截断处即 limit；返回的是副本，改它不影响调用方。
	got, cut = truncate(src, 3)
	assert.Equal(t, 3, cut)
	assert.True(t, bytes.Equal(got, []byte("abc")))
	got[0] = 'X'
	assert.Equal(t, byte('a'), src[0], "返回的应是副本，不与调用方共享底层数组")
}

// normalizeHeaders 把空 header 折成 jsonb 空对象（消除「显式 NULL」与列默认值的歧义），非空原样透传。
func TestNormalizeHeaders(t *testing.T) {
	assert.Equal(t, []byte("{}"), normalizeHeaders(nil))
	assert.Equal(t, []byte("{}"), normalizeHeaders(json.RawMessage{}))
	raw := json.RawMessage(`{"A":"b"}`)
	assert.Equal(t, []byte(raw), normalizeHeaders(raw))
}

// nullIfEmpty 把空字符串折成 SQL NULL（nullable text 列存 NULL 而非空串），非空原样。
func TestNullIfEmpty(t *testing.T) {
	assert.Nil(t, nullIfEmpty(""))
	assert.Equal(t, "curl", nullIfEmpty("curl"))
}

// extractHost 从 URL 抽 host（不含端口、路径、查询与片段）：scheme 可省，遇 :/?# 即止。
func TestExtractHost(t *testing.T) {
	cases := []struct {
		name   string
		rawURL string
		want   string
	}{
		{"带scheme带端口带路径", "https://a.example.com:8443/p?q=1#f", "a.example.com"},
		{"无scheme纯主机", "a.example.com", "a.example.com"},
		{"主机后跟路径", "a.example.com/x/y", "a.example.com"},
		{"主机后跟端口", "a.example.com:8080", "a.example.com"},
		{"只有scheme和主机", "http://a.example.com", "a.example.com"},
		{"主机后跟查询", "a.example.com?x=1", "a.example.com"},
		{"主机后跟片段", "a.example.com#frag", "a.example.com"},
		{"以端口开头没有主机", ":8080/x", ""},
		{"空串", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, extractHost(c.rawURL))
		})
	}
}

// extractPath 从 URL 抽 path（不含查询与片段）；没有路径（含空串）回退 "/"。
func TestExtractPath(t *testing.T) {
	cases := []struct {
		name   string
		rawURL string
		want   string
	}{
		{"空串回退根路径", "", "/"},
		{"没有路径回退根路径", "https://a.example.com", "/"},
		{"纯主机名", "a.example.com", "/"},
		{"带查询", "https://a.example.com/api?x=1", "/api"},
		{"带片段", "a.example.com/api/x#s", "/api/x"},
		{"多段路径", "a.example.com/x/y/z", "/x/y/z"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, extractPath(c.rawURL))
		})
	}
}

// stripScheme 只剥 http(s):// 前缀；恰好等于前缀本身的（后面什么都没有）不算有主机，不剥。
func TestStripScheme(t *testing.T) {
	assert.Equal(t, "a.example.com/x", stripScheme("https://a.example.com/x"))
	assert.Equal(t, "a.example.com", stripScheme("http://a.example.com"))
	assert.Equal(t, "ftp://x", stripScheme("ftp://x"), "别的 scheme 不剥")
	assert.Equal(t, "https://", stripScheme("https://"), "恰好是前缀本身不剥（后面没有主机）")
	assert.Empty(t, stripScheme(""))
	assert.Equal(t, "plain", stripScheme("plain"))
}
