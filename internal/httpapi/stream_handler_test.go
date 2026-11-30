package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/conversation"
)

// pagedConversations 按库的口径分页：每次至多 pageCap 条（库层把 limit 钳到上限）。
type pagedConversations struct {
	ConversationsAPI
	msgs    []conversation.Message
	pageCap int
}

func (p *pagedConversations) ListMessages(_ context.Context, _ string, afterSeq int64, limit int) ([]conversation.Message, error) {
	if limit > p.pageCap {
		limit = p.pageCap
	}
	var out []conversation.Message
	for _, m := range p.msgs {
		if m.Seq > afterSeq && len(out) < limit {
			out = append(out, m)
		}
	}
	return out, nil
}

// scriptedStream 交还预先排好的实时帧，发完即关闭（转发随之结束）。
type scriptedStream struct{ frames [][]byte }

type scriptedSub struct{ ch chan []byte }

func (s scriptedSub) Events() <-chan []byte { return s.ch }
func (s scriptedSub) Close() error          { return nil }

func (s scriptedStream) Subscribe(context.Context, string) EventSubscription {
	ch := make(chan []byte, len(s.frames))
	for _, f := range s.frames {
		ch <- f
	}
	close(ch)
	return scriptedSub{ch: ch}
}

func messages(from, to int64) []conversation.Message {
	var out []conversation.Message
	for seq := from; seq <= to; seq++ {
		out = append(out, conversation.Message{Seq: seq, ConversationID: "c", Role: conversation.RoleAssistant})
	}
	return out
}

func frame(t *testing.T, seq int64) []byte {
	t.Helper()
	b, err := json.Marshal(conversation.Message{Seq: seq, ConversationID: "c"})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var sseID = regexp.MustCompile(`(?m)^id: (\d+)$`)

func streamSeqs(t *testing.T, convs ConversationsAPI, stream EventStream, afterSeq int64) []int64 {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/conversations/:id/stream", streamHandler(convs, stream))
	req := httptest.NewRequest(http.MethodGet, "/conversations/c/stream?after_seq="+strconv.FormatInt(afterSeq, 10), nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var seqs []int64
	for _, m := range sseID.FindAllStringSubmatch(w.Body.String(), -1) {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		seqs = append(seqs, n)
	}
	return seqs
}

// 断线期间积压超过一页：补历史要读完积压再切实时——只补一页，中间的消息要刷新页面才看得到。
func TestStream_ReplaysWholeBacklog(t *testing.T) {
	convs := &pagedConversations{msgs: messages(1, 1200), pageCap: 500}
	seqs := streamSeqs(t, convs, scriptedStream{}, 0)
	if len(seqs) != 1200 || seqs[0] != 1 || seqs[len(seqs)-1] != 1200 {
		t.Fatalf("应补齐 1200 条历史，得 %d 条", len(seqs))
	}
}

// 并发写入的消息可能乱序广播（序号大的先到）：序号小的那条不是重复，照样转发；与补历史
// 重叠的才跳过。
func TestStream_ForwardsOutOfOrderLiveMessages(t *testing.T) {
	convs := &pagedConversations{msgs: messages(1, 3), pageCap: 500}
	stream := scriptedStream{frames: [][]byte{frame(t, 2), frame(t, 5), frame(t, 4)}}
	seqs := streamSeqs(t, convs, stream, 0)
	want := []int64{1, 2, 3, 5, 4}
	if len(seqs) != len(want) {
		t.Fatalf("应转发 %v，得 %v", want, seqs)
	}
	for i := range want {
		if seqs[i] != want[i] {
			t.Fatalf("应转发 %v，得 %v", want, seqs)
		}
	}
}
