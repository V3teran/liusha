package proxy

import (
	"io"
	"sync"
)

// bodyCapture 包住一条正在转发的消息体：读的一方（转发上游的 Transport、写回客户端的复制）拿到的
// 是源字节的原样流，途经的前 limit 字节另存一份供快照。它不预读、不缓冲整体，内存占用至多
// limit 字节——采集与转发是同一次读取，转发到哪里就采到哪里。
//
// 读取与取副本可能并发：上游提前响应时，Transport 仍在另一个协程里写请求体，响应侧已经在判定
// 与取快照，所以副本的读写都在锁内。
type bodyCapture struct {
	src io.ReadCloser

	mu    sync.Mutex
	limit int // 还要不要采：discard 之后为 0
	buf   []byte
	// over 记下见过落在上限之外的字节：消息体确实比采到的长。
	over bool
}

// newBodyCapture 包住 src；limit <= 0 时什么也不采（只转发），不会退化成无上限采集。
func newBodyCapture(src io.ReadCloser, limit int) *bodyCapture {
	return &bodyCapture{src: src, limit: limit}
}

// Read 原样转交源的读取结果，并把落在上限之内的部分追加到副本。
func (c *bodyCapture) Read(p []byte) (int, error) {
	n, err := c.src.Read(p)
	if n > 0 {
		c.record(p[:n])
	}
	return n, err
}

// Close 关闭源。
func (c *bodyCapture) Close() error { return c.src.Close() }

// Bytes 返回到目前为止采到的前缀的独立副本；nil 接收者（没有消息体）返回 nil。
func (c *bodyCapture) Bytes() []byte {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.buf) == 0 {
		return nil
	}
	return append([]byte(nil), c.buf...)
}

// full 报告副本是否已采满上限（之后的字节只转发、不再采）。
func (c *bodyCapture) full() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.limit > 0 && len(c.buf) >= c.limit
}

// truncatedAt 报告采到的副本是不是被上限截断了：是则返回上限（只采了前这么多字节），否则返回 0。
// 见过上限之外的字节就是截断；采满上限而后面的字节还没读到（响应采满即发布快照）时也按截断
// 报——之后的内容即使有也没有采集，宁可多说一句「可能不完整」，不让截了的报文冒充完整的。
func (c *bodyCapture) truncatedAt() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.limit > 0 && (c.over || len(c.buf) >= c.limit) {
		return c.limit
	}
	return 0
}

// discard 停止采集并释放已采的副本（流量被判定丢弃时），转发不受影响。
func (c *bodyCapture) discard() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.limit, c.buf = 0, nil
}

func (c *bodyCapture) record(chunk []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.limit - len(c.buf)
	if c.limit > 0 && len(chunk) > room {
		c.over = true
	}
	if room <= 0 {
		return
	}
	if len(chunk) > room {
		chunk = chunk[:room]
	}
	// 自己定容量：append 的倍增会让底层数组越过 limit，上限就不再是内存上限。
	if need := len(c.buf) + len(chunk); need > cap(c.buf) {
		grown := make([]byte, len(c.buf), min(c.limit, max(need, 2*cap(c.buf))))
		copy(grown, c.buf)
		c.buf = grown
	}
	c.buf = append(c.buf, chunk...)
}
