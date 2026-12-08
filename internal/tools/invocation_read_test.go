package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/textx"
	"github.com/V3teran/liusha/internal/toolinvocation"
)

// fakeInvocations 是工具调用记录读取面的替身：记下被问到的范围、那一次调用、读的位置、找的词与清单的筛选，
// 交出预设的结果。设了 text 就像真的存储一样按位置与长度切出一段；没设时原样交出 slice。
type fakeInvocations struct {
	slice  toolinvocation.OutputSlice // 预设的一段（设了 text 时只取它的工具名、参数摘要与截断标记）
	text   string                     // 完整输出
	search toolinvocation.OutputSearch
	calls  []toolinvocation.Summary
	err    error // Read / Search / List 交回的错误（覆盖 slice / search / calls）

	scope         toolinvocation.Scope // 最近一次被问到的范围
	readID        int64
	readOffset    int
	readLimit     int
	reads         int
	searchID      int64
	searchQuery   string
	searchMaxHits int
	searchAround  int
	searches      int
	listFilter    toolinvocation.ListFilter
	listLimit     int
}

func (f *fakeInvocations) Read(_ context.Context, scope toolinvocation.Scope, id int64, offset, limit int) (toolinvocation.OutputSlice, error) {
	f.reads++
	f.scope, f.readID, f.readOffset, f.readLimit = scope, id, offset, limit
	if f.text == "" {
		return f.slice, f.err
	}
	runes := []rune(f.text)
	s := toolinvocation.OutputSlice{Tool: f.slice.Tool, ArgsBrief: f.slice.ArgsBrief, Truncated: f.slice.Truncated, Total: len(runes)}
	if offset > len(runes) {
		offset = len(runes)
	}
	end := len(runes)
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	s.Offset, s.End, s.Text = offset, end, string(runes[offset:end])
	return s, f.err
}

func (f *fakeInvocations) Search(_ context.Context, scope toolinvocation.Scope, id int64, query string, maxHits, around int) (toolinvocation.OutputSearch, error) {
	f.searches++
	f.scope, f.searchID, f.searchQuery, f.searchMaxHits, f.searchAround = scope, id, query, maxHits, around
	return f.search, f.err
}

func (f *fakeInvocations) List(_ context.Context, scope toolinvocation.Scope, filter toolinvocation.ListFilter, limit int) ([]toolinvocation.Summary, error) {
	f.scope, f.listFilter, f.listLimit = scope, filter, limit
	return f.calls, f.err
}

// fakeGraph 是探索图读取面的替身：节点 → 产出它的动作（键不在表里的节点不属于本任务）；ambiguousRef
// 当作对应不止一个节点的编号前缀。
type fakeGraph struct {
	producers map[string]*explorationgraph.Node
	err       error
}

const ambiguousRef = "cccccccc"

func (g fakeGraph) ProducingAction(_ context.Context, _ string, ref string) (*explorationgraph.Node, error) {
	if g.err != nil {
		return nil, g.err
	}
	if ref == ambiguousRef {
		return nil, explorationgraph.ErrNodeRefAmbiguous
	}
	action, ok := g.producers[ref]
	if !ok {
		return nil, explorationgraph.ErrNodeNotInTask
	}
	return action, nil
}

// 节点编号要是合法的 UUID（工具在查图之前先核对格式）。
const (
	actionNode  = "11111111-1111-4111-8111-111111111111"
	factNode    = "22222222-2222-4222-8222-222222222222"
	goalNode    = "33333333-3333-4333-8333-333333333333"
	foreignNode = "44444444-4444-4444-8444-444444444444"
)

func invocationReadToolFor(f *fakeInvocations) *invocationReadTool {
	return newInvocationReadTool(Deps{TaskID: "task-1", Invocations: f, OutputWindowBytes: 65536}, []string{"*"}, 0)
}

// 读得到哪些调用随读的一方能用的工具走：名单里有通配是全部，否则就是名单里的那几个。读记录不扩大一个
// 角色看得到的东西——它自己调不了的工具，别人调用时交回的内容它也读不到。
func TestInvocationRead_ScopeFollowsReadersTools(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		names []string
		want  []string
	}{
		{[]string{"*"}, nil},
		{[]string{"web_fetch", "command_run", "invocation_read"}, []string{"web_fetch", "command_run", "invocation_read"}},
	} {
		f := &fakeInvocations{slice: toolinvocation.OutputSlice{Tool: "web_fetch", Text: "x", End: 1, Total: 1}}
		tool := newInvocationReadTool(Deps{TaskID: "task-1", Invocations: f, OutputWindowBytes: 65536}, tc.names, 0)
		for _, args := range []string{`{}`, `{"id":3}`, `{"id":3,"query":"x"}`} {
			_, _ = tool.Execute(ctx, []byte(args))
			if f.scope.TaskID != "task-1" || !slices.Equal(f.scope.Tools, tc.want) {
				t.Errorf("名单 %v、参数 %s：读的范围应是本任务的 %v，得 %+v", tc.names, args, tc.want, f.scope)
			}
		}
	}

	// 读不到（不存在、或那次调用的工具不在名单里）时说明两种可能，模型不会当成编号写错去反复试。
	f := &fakeInvocations{err: toolinvocation.ErrNotFound}
	for _, args := range []string{`{"id":7}`, `{"id":7,"query":"x"}`} {
		res, err := invocationReadToolFor(f).Execute(ctx, []byte(args))
		if err != nil || res.Error != "invocation_read: 本任务里没有你能读的第 7 次调用（编号不对，或那次调用的工具不在你能用的工具里）" {
			t.Errorf("%s：读不到的说明不符：%q err=%v", args, res.Error, err)
		}
	}
}

// 不带编号是列清单：按工具筛、按调用方标出、带着参数与输出字数——凭它找编号。清单为空时照实说。
func TestInvocationRead_List(t *testing.T) {
	ctx := context.Background()
	f := &fakeInvocations{calls: []toolinvocation.Summary{
		{ID: 12, Role: "executor", Tool: "web_fetch", ArgsBrief: "https://a.example/x", OutputChars: 3200},
		{ID: 9, Role: "executor", Tool: "command_run", ArgsBrief: "echo hi"},
	}}
	res, err := invocationReadToolFor(f).Execute(ctx, []byte(`{"tool":" web_fetch "}`))
	if err != nil || res.Error != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if f.listFilter != (toolinvocation.ListFilter{Tool: "web_fetch"}) || f.listLimit != invocationListLimit {
		t.Fatalf("清单应按工具筛、取上限条：filter=%+v limit=%d", f.listFilter, f.listLimit)
	}
	for _, want := range []string{"本任务的工具调用（最近的在前", "- 第 12 次：web_fetch（executor，3200 字）https://a.example/x", "- 第 9 次：command_run（executor，0 字）echo hi"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("清单应包含 %q，得：\n%s", want, res.Output)
		}
	}

	for args, want := range map[string]string{
		`{}`:                   "本任务的工具调用：没有你能读的调用。",
		`{"tool":"web_fetch"}`: "本任务的工具调用：没有你能读的 web_fetch 调用。",
	} {
		res, err := invocationReadToolFor(&fakeInvocations{}).Execute(ctx, []byte(args))
		if err != nil || res.Output != want {
			t.Errorf("%s：应得 %q，得 res=%+v err=%v", args, want, res, err)
		}
	}

	// 读不到记录是故障：原样交回错误，不冒充「还没有调用」。
	res, err = invocationReadToolFor(&fakeInvocations{err: errors.New("库不可用")}).Execute(ctx, nil)
	if err == nil || !strings.Contains(err.Error(), "库不可用") || res.Output != "" {
		t.Fatalf("列清单失败应交回错误，得 res=%+v err=%v", res, err)
	}
}

// 按节点列出：动作列它自己做过的调用；观察或结果列产出它的那个动作做过的——出处由系统记在动作名下，
// 不靠模型在观察里写。清单开头写明是哪个动作（指令的开头）。
func TestInvocationRead_ListByNode(t *testing.T) {
	ctx := context.Background()
	action := &explorationgraph.Node{ID: actionNode, Kind: core.KindAction,
		Content: json.RawMessage(`{"instruction":"读通告页，列出受影响的版本区间"}`)}
	graph := fakeGraph{producers: map[string]*explorationgraph.Node{actionNode: action, factNode: action, goalNode: nil}}
	f := &fakeInvocations{calls: []toolinvocation.Summary{{ID: 5, Role: "executor", Tool: "web_fetch", ArgsBrief: "https://a.example/x", OutputChars: 9}}}
	tool := newInvocationReadTool(Deps{TaskID: "task-1", Invocations: f, Graph: graph}, []string{"*"}, 0)

	res, err := tool.Execute(ctx, []byte(`{"node_id":"`+factNode+`","tool":"web_fetch"}`))
	if err != nil || res.Error != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if f.listFilter != (toolinvocation.ListFilter{Tool: "web_fetch", ActionID: actionNode}) {
		t.Fatalf("应只列产出这条观察的动作做过的调用：%+v", f.listFilter)
	}
	wantHead := "节点 " + factNode + " 由动作 [" + actionNode + "]（读通告页，列出受影响的版本区间）产出，这个动作做过的工具调用（最近的在前"
	if !strings.HasPrefix(res.Output, wantHead) || !strings.Contains(res.Output, "- 第 5 次：web_fetch") {
		t.Errorf("清单开头应写明是哪个动作：\n%s", res.Output)
	}

	res, _ = tool.Execute(ctx, []byte(`{"node_id":"`+actionNode+`"}`))
	if !strings.HasPrefix(res.Output, "动作 ["+actionNode+"]（读通告页，列出受影响的版本区间）做过的工具调用（") {
		t.Errorf("节点本身是动作时直接列它的调用：\n%s", res.Output)
	}

	for name, tc := range map[string]struct {
		tool       *invocationReadTool
		node       string
		wantError  string
		wantOutput string
	}{
		"认不出的编号":    {tool, "fact-1", "invocation_read: 本任务里没有节点 fact-1（填完整编号，或编号开头至少 8 位）", ""},
		"别的任务的节点":   {tool, foreignNode, "invocation_read: 本任务里没有节点 " + foreignNode + "（填完整编号，或编号开头至少 8 位）", ""},
		"前缀对应多个节点":  {tool, ambiguousRef, "invocation_read: 本任务里不止一个节点的编号以 " + ambiguousRef + " 开头，写全编号", ""},
		"目标不是动作产出的": {tool, goalNode, "", "节点 " + goalNode + " 不是由动作产出的，名下没有工具调用。"},
		"没装配图": {newInvocationReadTool(Deps{TaskID: "task-1", Invocations: f}, []string{"*"}, 0), factNode,
			"invocation_read: 探索图未装配，不能按节点列出", ""},
	} {
		before := f.listLimit
		f.listLimit = 0
		res, err := tc.tool.Execute(ctx, []byte(`{"node_id":"`+tc.node+`"}`))
		if err != nil || res.Error != tc.wantError || res.Output != tc.wantOutput {
			t.Errorf("%s：得 res=%+v err=%v", name, res, err)
		}
		if f.listLimit != 0 {
			t.Errorf("%s：找不到动作时不该去列调用", name)
		}
		f.listLimit = before
	}

	// 读图出错：作为工具错误交回，写明哪个节点。
	broken := newInvocationReadTool(Deps{TaskID: "task-1", Invocations: f, Graph: fakeGraph{err: errors.New("库不可用")}}, []string{"*"}, 0)
	res, _ = broken.Execute(ctx, []byte(`{"node_id":"`+factNode+`"}`))
	if res.Error != "invocation_read: 读取节点 "+factNode+" 失败：库不可用" {
		t.Errorf("读图出错的写法不符：%q", res.Error)
	}
}

// 输出不长：一次给全文，写明出自哪次调用（编号、工具、参数）与全文多长，没有分段的话。
func TestInvocationRead_ShortOutputIsWhole(t *testing.T) {
	f := &fakeInvocations{slice: toolinvocation.OutputSlice{
		Tool: "web_fetch", ArgsBrief: "https://a.example/x", Text: "网页正文", Offset: 0, End: 4, Total: 4,
	}}
	res, err := invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":12}`))
	if err != nil || res.Error != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if f.readID != 12 || f.readOffset != 0 || f.readLimit != invocationPreviewChars {
		t.Fatalf("应不带位置读这次调用的输出：id=%d offset=%d limit=%d", f.readID, f.readOffset, f.readLimit)
	}
	want := "第 12 次调用（web_fetch，https://a.example/x）的输出，全文 4 字：\n\n网页正文"
	if res.Output != want {
		t.Fatalf("得：\n%s\n期望：\n%s", res.Output, want)
	}

	// 比预览长、但一次读得完的：说了读多少就整份给。
	body := strings.Repeat("字", 5000)
	f.slice = toolinvocation.OutputSlice{Tool: "web_fetch", ArgsBrief: "https://a.example/x", Text: body, End: 5000, Total: 5000}
	res, _ = invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":12,"limit":20000}`))
	if f.readLimit != 20000 || !strings.Contains(res.Output, "全文 5000 字：\n\n"+body) || strings.Contains(res.Output, "本段") {
		t.Errorf("一次读得完的应整份给（limit=%d）：\n%.120s", f.readLimit, res.Output)
	}

	// 留存时被上限截掉的写明不完整；没有参数摘要的调用标识里只有工具。
	f.slice = toolinvocation.OutputSlice{Tool: "web_fetch", Text: "网页正文", End: 4, Total: 4, Truncated: true}
	res, _ = invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":12}`))
	if !strings.HasPrefix(res.Output, "第 12 次调用（web_fetch）的输出，全文 4 字（超出留存上限，末尾一部分没有留下）：\n\n网页正文") {
		t.Errorf("截断的写法不符：\n%s", res.Output)
	}
}

// 输出长、没说从哪读起：只给开头的预览与读法，不先塞一段多半不是要找的地方。
func TestInvocationRead_LongOutputGivesPreview(t *testing.T) {
	head := strings.Repeat("预", invocationPreviewChars)
	f := &fakeInvocations{slice: toolinvocation.OutputSlice{
		Tool: "web_fetch", ArgsBrief: "https://a.example/x", Text: head, Offset: 0, End: invocationPreviewChars, Total: 137000,
	}}
	res, err := invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":12}`))
	if err != nil || res.Error != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if f.readLimit != invocationPreviewChars {
		t.Fatalf("预览只应读开头 %d 字，实际读了 %d 字", invocationPreviewChars, f.readLimit)
	}
	for _, want := range []string{"共 137000 字，这是开头的 2000 字", head, "传 query", "offset=2000"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("预览应包含 %q，得：\n%.200s……", want, res.Output)
		}
	}
}

// 一段按字节截：中文一个字三个字节、英文一个，两种文本一段的字节数一样多——按字数限会让英文一段只有
// 中文一段的三分之一，同一页要多读几倍次。截在字符边界上，段的终点跟着改；装得下就整份给。
func TestInvocationRead_SliceIsCutByBytes(t *testing.T) {
	budget := chunkBudget(65536)
	cjk := strings.Repeat("字", 40000) // 120000 字节
	f := &fakeInvocations{text: cjk, slice: toolinvocation.OutputSlice{Tool: "web_fetch", ArgsBrief: "https://a.example/x"}}
	res, _ := invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":12,"offset":0,"limit":40000}`))
	kept := budget / 3 // 截在字符边界上：21162 个字，63486 字节
	for _, want := range []string{fmt.Sprintf("全文 40000 字，本段 0–%d：\n\n", kept), strings.Repeat("字", kept) + "\n\n（未读完：续读传 offset=" + fmt.Sprint(kept) + "）"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("这一段应包含 %q", want[:60]+"…")
		}
	}
	// 照着提示续读，读到末尾：不再提续读
	res, _ = invocationReadToolFor(f).Execute(context.Background(), []byte(fmt.Sprintf(`{"id":12,"offset":%d}`, kept)))
	if !strings.Contains(res.Output, fmt.Sprintf("本段 %d–40000：\n\n", kept)) || strings.Contains(res.Output, "未读完") {
		t.Errorf("读到末尾的写法不符：\n%.120s", res.Output)
	}

	ascii := strings.Repeat("a", 60000) // 60000 字节，一段装得下：整份给，不分段
	f.text, f.slice = ascii, toolinvocation.OutputSlice{Tool: "command_run"}
	res, _ = invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":13,"limit":60000}`))
	if f.readLimit != 60000 || !strings.HasSuffix(res.Output, "全文 60000 字：\n\n"+ascii) || strings.Contains(res.Output, "本段") || strings.Contains(res.Output, "未读完") {
		t.Errorf("60000 字节的英文整份给，不该分段（limit=%d）：\n%.80s", f.readLimit, res.Output)
	}

	// 给了的 limit 比字节预算小：按它读。
	res, _ = invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":13,"limit":2000}`))
	if f.readLimit != 2000 || !strings.Contains(res.Output, "本段 0–2000：\n\n"+ascii[:2000]+"\n\n（未读完：续读传 offset=2000）") {
		t.Errorf("给了更小的 limit 应按它读：limit=%d\n%.80s", f.readLimit, res.Output)
	}

	// 窗口配得很小时也有下限，读得动；下限按字节算，不会因为取回的多就越过它。
	narrow := newInvocationReadTool(Deps{TaskID: "task-1", Invocations: f, OutputWindowBytes: 1024}, []string{"*"}, 0)
	res, _ = narrow.Execute(context.Background(), []byte(`{"id":13,"offset":0,"limit":60000}`))
	if f.readLimit != minOutputChunkBytes || len(res.Output) > minOutputChunkBytes+1024 {
		t.Errorf("窗口 1024 时一次读下限 %d 字节，得 limit=%d、结果 %d 字节", minOutputChunkBytes, f.readLimit, len(res.Output))
	}
}

// 输出长、说了从哪读起：给那一段，写明是全文的哪一段、怎么续读；读到末尾不再提续读。
func TestInvocationRead_LongOutputSlice(t *testing.T) {
	part := strings.Repeat("段", 2000)
	f := &fakeInvocations{slice: toolinvocation.OutputSlice{
		Tool: "web_fetch", ArgsBrief: "https://a.example/x", Text: part, Offset: 2000, End: 4000, Total: 137000,
	}}
	res, err := invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":12,"offset":2000}`))
	if err != nil || res.Error != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if f.readOffset != 2000 || f.readLimit != chunkBudget(65536) {
		t.Fatalf("只给了 offset 时读到字节预算为止：offset=%d limit=%d", f.readOffset, f.readLimit)
	}
	for _, want := range []string{"全文 137000 字，本段 2000–4000：\n\n" + part, "（未读完：续读传 offset=4000）"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("这一段应包含 %q，得：\n%.200s……", want, res.Output)
		}
	}

	// offset=0 配 limit 也算说了从哪读起：读开头一段，不是预览。
	res, _ = invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":12,"offset":0,"limit":2000}`))
	if f.readOffset != 0 || f.readLimit != 2000 || strings.Contains(res.Output, "传 query") {
		t.Errorf("offset=0 带 limit 应读一段而不是预览：offset=%d limit=%d\n%.200s", f.readOffset, f.readLimit, res.Output)
	}

	f.slice = toolinvocation.OutputSlice{Tool: "web_fetch", Text: "结尾", Offset: 136998, End: 137000, Total: 137000}
	res, _ = invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":12,"offset":136998}`))
	if !strings.Contains(res.Output, "本段 136998–137000") || strings.Contains(res.Output, "续读") {
		t.Errorf("读到末尾的写法不符：\n%s", res.Output)
	}
}

// 带词是在这一次调用的完整输出里找：不读内容，给出每处的位置与前后文。
func TestInvocationRead_Search(t *testing.T) {
	f := &fakeInvocations{search: toolinvocation.OutputSearch{
		Tool: "web_fetch", ArgsBrief: "https://a.example/x", Total: 137000,
		Hits: []textx.Hit{
			{Offset: 5120, Before: "server 2.5.x ", Match: "受影响", After: " 的版本：2.5.0 – 2.5.30", MoreBefore: true},
			{Offset: 9800, Match: "受影响", After: "范围", MoreAfter: true},
			{Offset: 15000, Before: "也\n是", Match: "受影响", After: "。\n下一行"},
		},
	}}
	res, err := invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":12,"query":"  受影响 ","offset":999}`))
	if err != nil || res.Error != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if f.searches != 1 || f.reads != 0 {
		t.Fatalf("带了词就只找不读：找 %d 次、读 %d 次", f.searches, f.reads)
	}
	if f.searchID != 12 || f.searchQuery != "受影响" || f.searchMaxHits != findMaxHits || f.searchAround != findAroundRunes {
		t.Fatalf("找的调用、词、上限、前后文不符：id=%d query=%q maxHits=%d around=%d", f.searchID, f.searchQuery, f.searchMaxHits, f.searchAround)
	}
	want := "第 12 次调用（web_fetch，https://a.example/x）的输出共 137000 字，其中「受影响」出现在 3 处。" +
		"各处的位置（全文的第几个字）与前后文：\n" +
		"- offset 5120：…server 2.5.x 受影响 的版本：2.5.0 – 2.5.30\n" +
		"- offset 9800：受影响范围…\n" +
		"- offset 15000：也 是受影响。 下一行\n" +
		"\n要读某一处前后的更多内容：把 offset 设在它的位置附近，limit 设成要读的字数。"
	if res.Output != want {
		t.Fatalf("得：\n%s\n期望：\n%s", res.Output, want)
	}

	// 命中处多于列出的上限：说清只列了前几处。
	f.search.More = true
	res, _ = invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":12,"query":"受影响"}`))
	if !strings.Contains(res.Output, "出现在 3 处以上，这里只列出前 3 处——要更准，换更具体的词。各处的位置") {
		t.Errorf("超出上限的写法不符：\n%.200s", res.Output)
	}

	// 找不到：照实说，给出下一步。
	f.search = toolinvocation.OutputSearch{Tool: "web_fetch", ArgsBrief: "https://a.example/x", Total: 137000, Truncated: true}
	res, _ = invocationReadToolFor(f).Execute(context.Background(), []byte(`{"id":12,"query":"没有的词"}`))
	if res.Output != "第 12 次调用（web_fetch，https://a.example/x）的输出共 137000 字（超出留存上限，末尾一部分没有留下），其中找不到「没有的词」——换个词再找，或不带 query 先读开头。\n" {
		t.Errorf("找不到的写法不符：\n%s", res.Output)
	}
}

// 参数不合法、记录读不到、没有留下输出：各自的交回。
func TestInvocationRead_Errors(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		f    *fakeInvocations
		args string
		want string
	}{
		"不是 JSON":   {&fakeInvocations{}, `{`, "invocation_read: 解析参数失败"},
		"负的 offset": {&fakeInvocations{}, `{"id":1,"offset":-1}`, "invocation_read: offset 与 limit 不能为负"},
		"编号从 1 起":   {&fakeInvocations{}, `{"id":0}`, "invocation_read: id 从 1 起"},
		"词太长":       {&fakeInvocations{}, `{"id":7,"query":"` + strings.Repeat("长", findQueryMaxRunes+1) + `"}`, "invocation_read: query 至多 200 个字"},
		"找词不带编号":    {&fakeInvocations{}, `{"query":"launcher"}`, "invocation_read: query 要和 id 一起用"},
		"位置超出全文":    {&fakeInvocations{slice: toolinvocation.OutputSlice{Total: 100}}, `{"id":7,"offset":100}`, "invocation_read: offset 100 超出完整输出（共 100 字）"},
	} {
		res, err := invocationReadToolFor(tc.f).Execute(ctx, []byte(tc.args))
		if err != nil || !strings.HasPrefix(res.Error, tc.want) {
			t.Errorf("%s：应得工具错误 %q，得 %q err=%v", name, tc.want, res.Error, err)
		}
	}
	// 参数不合法就不去读记录。
	f := &fakeInvocations{err: toolinvocation.ErrNotFound}
	if _, _ = invocationReadToolFor(f).Execute(ctx, []byte(`{"id":0}`)); f.reads+f.searches != 0 {
		t.Errorf("编号不合法时不应读记录：读了 %d 次", f.reads+f.searches)
	}

	// 读库出错是故障，不冒充「没有这一次调用」。
	f = &fakeInvocations{err: errors.New("库不可用")}
	if res, err := invocationReadToolFor(f).Execute(ctx, []byte(`{"id":7}`)); err == nil || res.Error != "" {
		t.Errorf("读库失败应交回错误：得 res=%+v err=%v", res, err)
	}
	if res, err := invocationReadToolFor(f).Execute(ctx, []byte(`{"id":7,"query":"x"}`)); err == nil || res.Error != "" {
		t.Errorf("找的时候读库失败应交回错误：得 res=%+v err=%v", res, err)
	}

	// 没有留下输出的调用照实说；词只有空白时不算找，照常读。
	res, _ := invocationReadToolFor(&fakeInvocations{slice: toolinvocation.OutputSlice{Tool: "command_run"}}).Execute(ctx, []byte(`{"id":7}`))
	if res.Output != "第 7 次调用（command_run）没有留下输出。" {
		t.Errorf("没有输出的写法不符：\n%s", res.Output)
	}
	f = &fakeInvocations{slice: toolinvocation.OutputSlice{Tool: "echo", Text: "hi", End: 2, Total: 2}}
	res, _ = invocationReadToolFor(f).Execute(ctx, []byte(`{"id":7,"query":"   "}`))
	if f.searches != 0 || f.reads != 1 || !strings.Contains(res.Output, "hi") {
		t.Errorf("空白的词不算找：找 %d 次、读 %d 次\n%s", f.searches, f.reads, res.Output)
	}

	// 没装配读取面：作为工具错误交回。
	res, err := newInvocationReadTool(Deps{}, []string{"*"}, 0).Execute(ctx, []byte(`{"id":7}`))
	if err != nil || res.Error != "invocation_read: 工具调用记录未装配" {
		t.Errorf("未装配应作为工具错误交回：得 %q err=%v", res.Error, err)
	}
}

// 调用标识：有参数摘要时带上，没有时只有工具。
func TestCallLabel(t *testing.T) {
	if got := callLabel(3, "web_fetch", "https://a.example/x"); got != "第 3 次调用（web_fetch，https://a.example/x）" {
		t.Errorf("得 %q", got)
	}
	if got := callLabel(3, "echo", ""); got != "第 3 次调用（echo）" {
		t.Errorf("得 %q", got)
	}
	if got := oneLine("a\n  b\t c "); got != "a b c" {
		t.Errorf("得 %q", got)
	}
}
