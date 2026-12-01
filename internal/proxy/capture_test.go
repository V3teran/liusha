package proxy

import (
	"bytes"
	"crypto/rand"
	"io"
	"testing"
	"testing/iotest"
)

// 流经 bodyCapture 的字节原样交给读的一方；副本只留前 limit 字节，底层数组也不越过 limit
// （内存上限就是采集上限，与源有多大无关）。
func TestBodyCapture_PassesThroughAndBoundsMemory(t *testing.T) {
	src := make([]byte, 4<<20)
	_, _ = rand.Read(src)
	const limit = 1000
	c := newBodyCapture(io.NopCloser(iotest.HalfReader(bytes.NewReader(src))), limit)

	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, src) {
		t.Fatal("读到的字节应与源完全一致")
	}
	if !bytes.Equal(c.Bytes(), src[:limit]) {
		t.Fatalf("副本应为前 %d 字节，得 %d 字节", limit, len(c.Bytes()))
	}
	if c.cap() > limit {
		t.Fatalf("副本的底层数组不应越过上限：cap=%d limit=%d", c.cap(), limit)
	}
	if !c.full() {
		t.Fatal("采满上限后 full 应为真")
	}
}

func (c *bodyCapture) cap() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cap(c.buf)
}

// limit <= 0 只转发、什么也不采；discard 之后不再采并释放副本；nil 接收者安全。
func TestBodyCapture_NoCaptureCases(t *testing.T) {
	c := newBodyCapture(io.NopCloser(bytes.NewReader([]byte("abc"))), 0)
	if got, _ := io.ReadAll(c); string(got) != "abc" || c.Bytes() != nil || c.full() {
		t.Fatalf("limit=0 应只转发：读到 %q，副本 %q", got, c.Bytes())
	}

	c = newBodyCapture(io.NopCloser(bytes.NewReader([]byte("abcdef"))), 10)
	buf := make([]byte, 3)
	_, _ = io.ReadFull(c, buf)
	c.discard()
	rest, _ := io.ReadAll(c)
	if string(rest) != "def" || c.Bytes() != nil {
		t.Fatalf("discard 后应照常转发、不再采：读到 %q，副本 %q", rest, c.Bytes())
	}

	var none *bodyCapture
	none.discard()
	if none.Bytes() != nil {
		t.Fatal("nil 接收者的副本应为 nil")
	}
}

// 读（转发协程）与取副本（响应侧）并发：-race 下不得有数据竞争，副本始终是源的前缀。
func TestBodyCapture_ConcurrentReadAndSnapshot(t *testing.T) {
	src := bytes.Repeat([]byte("0123456789"), 10000)
	c := newBodyCapture(io.NopCloser(iotest.OneByteReader(bytes.NewReader(src))), 5000)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, c)
	}()
	for {
		snap := c.Bytes()
		if !bytes.HasPrefix(src, snap) {
			t.Fatal("副本应始终是源的前缀")
		}
		select {
		case <-done:
			if len(c.Bytes()) != 5000 {
				t.Fatalf("读完后副本应采满 5000 字节，得 %d", len(c.Bytes()))
			}
			return
		default:
		}
	}
}
