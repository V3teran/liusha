package httprepro

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/V3teran/liusha/internal/evaluator"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/google/uuid"
)

// 复现通道用哨兵错误告诉中立的复现门失败属于哪一类：配方缺陷（一次出圈）、目标不可达
// （计入重试阶梯）。门与评估者只认哨兵，不认本形状的错误文本。
func TestReplay_ClassifiesFailuresWithSentinels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("leaked-secret"))
	}))
	defer srv.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占用端口失败: %v", err)
	}
	closedURL := "http://" + ln.Addr().String() + "/x"
	_ = ln.Close() // 端口释放后无人监听：连接被拒

	envelope := func(url, assert string) json.RawMessage {
		return json.RawMessage(`{"kind":"http","recipe":{"request":{"method":"GET","url":"` + url + `","headers":{},"body":""}},"assert":` + assert + `}`)
	}
	cases := []struct {
		name    string
		in      json.RawMessage
		wantErr error
	}{
		{"信封不是对象", json.RawMessage(`[1]`), evaluator.ErrInvalidRecipe},
		{"别的形状的配方", json.RawMessage(`{"kind":"steps","recipe":{"steps":"s"},"assert":{}}`), evaluator.ErrInvalidRecipe},
		{"无坐实谓词", envelope(srv.URL, `{}`), evaluator.ErrInvalidRecipe},
		{"相对 URL", envelope("/rel", `{"status_code":200}`), evaluator.ErrInvalidRecipe},
		{"目标不可达", envelope(closedURL, `{"body_contains":["leaked-secret"]}`), evaluator.ErrTargetUnreachable},
	}
	r := NewReplayer(http.DefaultClient)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := r.Replay(context.Background(), tc.in); !errors.Is(err, tc.wantErr) {
				t.Fatalf("期望 %v，得 %v", tc.wantErr, err)
			}
		})
	}

	res, err := r.Replay(context.Background(), envelope(srv.URL, `{"body_contains":["leaked-secret"]}`))
	if err != nil {
		t.Fatalf("可达目标的合法配方应重放成功: %v", err)
	}
	var ev struct {
		AssertPassed bool `json:"assert_passed"`
	}
	if err := json.Unmarshal(res.Evidence, &ev); err != nil || !ev.AssertPassed {
		t.Fatalf("断言应命中: %s err=%v", res.Evidence, err)
	}
}

// 证据里带着断言的命中条数与总条数（assert_hit / assert_total）：复现门据它区分「一条都没命中」
// （直接证伪）与「命中了一部分」（交评估者），键名与评估者读的是同一份。
func TestReplay_EvidenceCarriesAssertCounts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("uid=33(www-data)"))
	}))
	defer srv.Close()

	envelope := func(assert string) json.RawMessage {
		return json.RawMessage(`{"kind":"http","recipe":{"request":{"method":"GET","url":"` + srv.URL + `","headers":{},"body":""}},"assert":` + assert + `}`)
	}
	r := NewReplayer(http.DefaultClient)
	cases := []struct {
		name       string
		assert     string
		wantPassed bool
		wantHit    int
		wantTotal  int
	}{
		{"全部命中", `{"status_code":200,"body_contains":["uid=33(www-data)"]}`, true, 2, 2},
		{"部分命中", `{"status_code":200,"header_contains":{"Content-Type":"php"}}`, false, 1, 2},
		{"一条都没命中", `{"status_code":500,"body_contains":["root:x:0:0"]}`, false, 0, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := r.Replay(context.Background(), envelope(tc.assert))
			if err != nil {
				t.Fatalf("重放应成功: %v", err)
			}
			var ev struct {
				AssertPassed  bool     `json:"assert_passed"`
				AssertHit     int      `json:"assert_hit"`
				AssertTotal   int      `json:"assert_total"`
				AssertReasons []string `json:"assert_reasons"`
			}
			if err := json.Unmarshal(res.Evidence, &ev); err != nil {
				t.Fatalf("解析证据: %v（%s）", err, res.Evidence)
			}
			if ev.AssertPassed != tc.wantPassed || ev.AssertHit != tc.wantHit || ev.AssertTotal != tc.wantTotal || len(ev.AssertReasons) != tc.wantTotal {
				t.Fatalf("证据 = %s，期望 passed=%v hit=%d total=%d", res.Evidence, tc.wantPassed, tc.wantHit, tc.wantTotal)
			}
		})
	}
}

type discardSink struct{}

func (discardSink) Record(context.Context, evaluator.ConfirmedClaim) error { return nil }

type judgeFunc func(context.Context, evaluator.JudgeInput) (evaluator.Verdict, error)

func (f judgeFunc) Judge(ctx context.Context, in evaluator.JudgeInput) (evaluator.Verdict, error) {
	return f(ctx, in)
}

// 真复现通道 → 复现门 → 真图，走一遍机器护栏：断言命中了一部分的主张进评估者（证伪的原因是评估者
// 给的），一条都没命中的被护栏直接证伪、不进评估者。护栏读的 assert_hit / assert_total 就是本通道
// 写进证据的那两个键。
func TestReplay_GateDecidesOnTheCountsTheChannelWrites(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("uid=33(www-data)"))
	}))
	defer srv.Close()

	const taskID = "t-gate"
	store := explorationgraph.NewMemoryStore()
	judged := 0
	gate := evaluator.New(store, discardSink{}).
		WithReplayer(Name, NewReplayer(srv.Client())).
		WithJudge(judgeFunc(func(context.Context, evaluator.JudgeInput) (evaluator.Verdict, error) {
			judged++
			return evaluator.Verdict{Verdict: evaluator.VerdictRefuted, RefuteReason: explorationgraph.RefuteClaimInvalid, Reasoning: "命中的状态码在正常响应里也有"}, nil
		}))

	verify := func(t *testing.T, assert string) explorationgraph.Node {
		t.Helper()
		hypID := uuid.NewString()
		pending := explorationgraph.VerificationPending
		if _, err := store.CreateNode(context.Background(), explorationgraph.Node{
			ID: hypID, TaskID: taskID, Kind: core.KindObservation, SourceType: explorationgraph.SourceExecutor,
			Content: []byte(`{"statement":"s"}`), VerificationStatus: &pending,
		}); err != nil {
			t.Fatalf("预建假设失败: %v", err)
		}
		if ok, err := store.ClaimHypothesis(context.Background(), taskID, hypID, "run-1"); err != nil || !ok {
			t.Fatalf("认领假设失败: ok=%v err=%v", ok, err)
		}
		node, err := gate.Promote(context.Background(), evaluator.Claim{
			TaskID: taskID, NodeID: hypID, ClaimedBy: "run-1",
			Repro:   json.RawMessage(`{"kind":"http","recipe":{"request":{"method":"GET","url":"` + srv.URL + `","headers":{},"body":""}},"assert":` + assert + `}`),
			Content: json.RawMessage(`{"statement":"s"}`),
		})
		if err != nil || node != nil {
			t.Fatalf("两条都证伪，不建结果: node=%v err=%v", node, err)
		}
		got, err := store.GetNode(context.Background(), hypID)
		if err != nil {
			t.Fatalf("读回假设失败: %v", err)
		}
		return *got
	}

	partial := verify(t, `{"status_code":200,"header_contains":{"Content-Type":"php"}}`)
	if judged != 1 || partial.RefuteReason() != explorationgraph.RefuteClaimInvalid {
		t.Fatalf("部分命中应交评估者、按它给的原因证伪: judged=%d reason=%q", judged, partial.RefuteReason())
	}

	nothing := verify(t, `{"status_code":500,"body_contains":["root:x:0:0"]}`)
	if judged != 1 || nothing.RefuteReason() != explorationgraph.RefuteNotReproducible {
		t.Fatalf("一条都没命中应由护栏直接证伪、不进评估者: judged=%d reason=%q", judged, nothing.RefuteReason())
	}
}
