//go:build integration

package conversation_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/dbtest"

	"github.com/jackc/pgx/v5"
)

// store 往返：验证 scan 字段顺序、COALESCE/NULLIF、bigserial seq 递增、增量拉取。
func TestConversationStore_RoundTrip(t *testing.T) {
	pool := dbtest.NewPgPool(t) // 先起库：容器启动耗时不计入下方用例超时
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store := conversation.NewStore(pool)

	// 1. 建会话（空 title/taskID → 应存 NULL，读回空串）
	c, err := store.CreateConversation(ctx, "", "")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if c.ID == "" {
		t.Fatal("会话 ID 为空")
	}
	if c.Title != "" || c.TaskID != "" {
		t.Errorf("空字段应读回空串: title=%q task=%q", c.Title, c.TaskID)
	}
	t.Cleanup(func() {
		// message 经 FK CASCADE 随会话删。
		fctx, fc := context.WithTimeout(t.Context(), 10*time.Second)
		defer fc()
		_, _ = pool.Exec(fctx, "DELETE FROM conversation WHERE id=$1", c.ID)
	})

	// 2. 追加普通消息 + 带 metadata 的 event 消息
	m1, err := store.AppendMessage(ctx, c.ID, conversation.RoleUser, conversation.KindMessage, "扫这个站找 SQLi", nil)
	if err != nil {
		t.Fatalf("AppendMessage 1: %v", err)
	}
	meta := json.RawMessage(`{"tool":"command_run","tag":"sqlmap"}`)
	m2, err := store.AppendMessage(ctx, c.ID, conversation.RoleAssistant, conversation.KindEvent, "sqlmap 注入确认", meta)
	if err != nil {
		t.Fatalf("AppendMessage 2: %v", err)
	}

	// 3. seq 应递增（稳定顺序键）
	if m2.Seq <= m1.Seq {
		t.Errorf("seq 应递增: m1=%d m2=%d", m1.Seq, m2.Seq)
	}

	// 4. ListMessages 全量回看
	msgs, err := store.ListMessages(ctx, c.ID, 0, 100)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("应 2 条消息，得 %d", len(msgs))
	}
	if msgs[0].Seq != m1.Seq || msgs[1].Seq != m2.Seq {
		t.Errorf("消息应按 seq 升序: %d,%d vs %d,%d", msgs[0].Seq, msgs[1].Seq, m1.Seq, m2.Seq)
	}
	if msgs[0].Content != "扫这个站找 SQLi" || msgs[0].Role != conversation.RoleUser {
		t.Errorf("消息1 内容/角色错: %q / %q", msgs[0].Content, msgs[0].Role)
	}
	if string(msgs[1].Metadata) == "" || msgs[1].Kind != conversation.KindEvent {
		t.Errorf("event 消息 metadata/kind 错: %q / %q", msgs[1].Metadata, msgs[1].Kind)
	}

	// 5. 增量拉取：seq>m1.Seq 只应得 m2
	inc, err := store.ListMessages(ctx, c.ID, m1.Seq, 100)
	if err != nil {
		t.Fatalf("增量 ListMessages: %v", err)
	}
	if len(inc) != 1 || inc[0].Seq != m2.Seq {
		t.Errorf("增量拉取应只得 m2，得 %d 条", len(inc))
	}

	// 6. SetTitle 回填 + GetConversation 读回
	if err := store.SetTitle(ctx, c.ID, "SQLi 扫描会话"); err != nil {
		t.Fatalf("SetTitle: %v", err)
	}
	got, err := store.GetConversation(ctx, c.ID)
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if got.Title != "SQLi 扫描会话" {
		t.Errorf("标题回填失败: %q", got.Title)
	}
}

// SetMessageMetadata 是下发收口点的落位改写通道：附件引用随落位从暂存路径
// 改写为 inbox 路径。会话+seq 双重定位——改错行 = 芯片指向别人的文件。
func TestSetMessageMetadata(t *testing.T) {
	pool := dbtest.NewPgPool(t) // 先起库：容器启动耗时不计入下方用例超时
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store := conversation.NewStore(pool)

	c, err := store.CreateConversation(ctx, "meta-relink", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, "DELETE FROM conversation WHERE id=$1", c.ID) })

	m1, err := store.AppendMessage(ctx, c.ID, conversation.RoleUser, conversation.KindMessage, "第一条", nil)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.AppendMessage(ctx, c.ID, conversation.RoleUser, conversation.KindMessage, "第二条", nil)
	if err != nil {
		t.Fatal(err)
	}

	relinked, _ := json.Marshal(map[string]any{"attachments": []map[string]any{
		{"name": "a.txt", "size": 3, "path": "asg/task/inbox/a.txt"},
	}})
	if err := store.SetMessageMetadata(ctx, c.ID, m2.Seq, relinked); err != nil {
		t.Fatalf("改写第二条: %v", err)
	}

	// 只动目标行：第一条 metadata 不受波及，第二条读回新值
	msgs, err := store.ListMessages(ctx, c.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].Seq != m1.Seq || msgs[1].Seq != m2.Seq {
		t.Fatalf("应按 seq 读回两条消息，得到 %d 条", len(msgs))
	}
	got1, got2 := msgs[0], msgs[1]
	if got1.Metadata != nil {
		t.Fatalf("第一条 metadata 不应被波及: %s", got1.Metadata)
	}
	// jsonb 会规范化键序，按值比较而非字节串比较
	var want, got any
	if err := json.Unmarshal(relinked, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got2.Metadata, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("第二条 metadata 应被改写: %s", got2.Metadata)
	}

	// 不存在的 seq：明确报错（静默成功会让改写丢失无从察觉）
	if err := store.SetMessageMetadata(ctx, c.ID, 999999999, relinked); err == nil {
		t.Fatal("改写不存在的消息应报错")
	}
}

// 不存在的会话：写操作与读消息都必须报告「不存在」（pgx.ErrNoRows），而不是
// 影响 0 行的静默成功或空列表——API 层据此返回 404，前端据此区分「已删除」与「暂无消息」。
func TestConversationStore_MissingConversationIsNotFound(t *testing.T) {
	pool := dbtest.NewPgPool(t) // 先起库：容器启动耗时不计入下方用例超时
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store := conversation.NewStore(pool)

	const missing = "9b2e4c1d-7a3f-4e8b-b6d5-0c1a2f3e4d5c"
	if err := store.SetTitle(ctx, missing, "t"); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("SetTitle 不存在的会话应返回 ErrNoRows，得 %v", err)
	}
	if _, err := store.DeleteConversation(ctx, missing); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("DeleteConversation 不存在的会话应返回 ErrNoRows，得 %v", err)
	}
	if _, err := store.ListMessages(ctx, missing, 0, 10); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("ListMessages 不存在的会话应返回 ErrNoRows，得 %v", err)
	}

	// 存在但零消息的会话：空列表、无错误（与「不存在」区分开）。
	c, err := store.CreateConversation(ctx, "", "")
	if err != nil {
		t.Fatalf("建会话: %v", err)
	}
	defer func() { _, _ = store.DeleteConversation(t.Context(), c.ID) }()
	msgs, err := store.ListMessages(ctx, c.ID, 0, 10)
	if err != nil || len(msgs) != 0 {
		t.Errorf("零消息会话应返回空列表无错误，得 len=%d err=%v", len(msgs), err)
	}
	if err := store.SetTitle(ctx, c.ID, "改名"); err != nil {
		t.Errorf("存在的会话改名应成功，得 %v", err)
	}
}

// 关键词搜索在后端执行，覆盖全部会话：匹配标题、所属任务的目标或会话 ID 前缀；列表与计数同口径，
// 分页在搜索结果上进行；搜索词按字面匹配。
func TestListConversations_Search(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx := context.Background() //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后，这里必须是独立的 Background
	store := conversation.NewStore(pool)
	assignment := dbtest.SeedAssignment(t, pool)
	var taskID string
	if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal, sandbox) VALUES ($1, '测试商城 shop.local 的越权', 'main') RETURNING id`,
		assignment).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	byGoal, err := store.CreateConversation(ctx, "未命名", taskID)
	if err != nil {
		t.Fatal(err)
	}
	byTitle, err := store.CreateConversation(ctx, "订单 user_id 越权排查", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateConversation(ctx, "普通会话", ""); err != nil {
		t.Fatal(err)
	}

	ids := func(f conversation.ListFilter) []string {
		t.Helper()
		convs, _, err := store.ListConversations(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		n, err := store.CountConversations(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		if f.Limit == 0 && n != len(convs) {
			t.Fatalf("计数 %d 与列表 %d 不同口径", n, len(convs))
		}
		out := make([]string, 0, len(convs))
		for _, c := range convs {
			out = append(out, c.ID)
		}
		return out
	}
	expect := func(name string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
			t.Errorf("%s: 得 %v，期望 %v", name, got, want)
		}
	}
	expect("任务目标", ids(conversation.ListFilter{Search: "商城"}), byGoal.ID)
	expect("标题", ids(conversation.ListFilter{Search: "排查"}), byTitle.ID)
	expect("下划线按字面", ids(conversation.ListFilter{Search: "user_id"}), byTitle.ID)
	expect("ID 前缀", ids(conversation.ListFilter{Search: byTitle.ID[:8]}), byTitle.ID)
	expect("无匹配", ids(conversation.ListFilter{Search: "userXid"}))

	page, more, err := store.ListConversations(ctx, conversation.ListFilter{Search: "越权", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 1 || !more {
		t.Fatalf("分页在搜索结果上进行：首页 1 条且还有更多，得 %d 条 more=%v", len(page), more)
	}
}
