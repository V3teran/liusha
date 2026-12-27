//go:build integration

package llmconfig

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/dbtest"
)

// TestStoreSemanticsPostgres 锁定 llm_provider / llm_pool_member 写路径的错误语义：
// 重复新建 → ErrConflict；更新/删除/清密钥的「不存在」→ 包装 pgx.ErrNoRows；
// 无环境变量可回落时清除已存密钥 → ErrConflict；非法角色、负顺位 → ErrInvalid。
// 各阶段依次作用在同一份库上：池成员阶段引用的是新建阶段留下的 keyed。
func TestStoreSemanticsPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	for _, q := range []string{"DELETE FROM llm_pool_member", "DELETE FROM llm_provider"} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("清理: %v", err)
		}
	}
	s := NewStore(pool)

	keyed := checkProviderCreateAndNames(ctx, t, s)
	checkProviderUpdate(ctx, t, s, keyed)
	checkPoolMembers(ctx, t, s)

	if _, err := s.CreateProvider(ctx, ProviderParams{Code: "bad", Type: ProviderTypeOpenAIChatCompletions, BaseURL: "u", DefaultModel: "m", ContextWindow: 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("落库前同样校验，got %v", err)
	}
}

// checkProviderCreateAndNames：新建按协议补缺省的请求画像；重复新建、显示名称撞车（新建或改名）
// 都是 ErrConflict；删除返回被删的那一行。返回留在库里的 keyed（后续阶段在它上面改）。
func checkProviderCreateAndNames(ctx context.Context, t *testing.T, s *Store) ProviderParams {
	keyed := ProviderParams{
		Code: "keyed", DisplayName: "主力", Type: ProviderTypeAnthropicMessages, BaseURL: "https://api.example.com",
		DefaultModel: "m", ContextWindow: 1000, MaxTokens: 8192, ReasoningEffort: "high",
		EncryptedAPIKey: []byte("sealed"), APIKeyLast4: "abcd", Enabled: true,
	}
	created, err := s.CreateProvider(ctx, keyed)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.ReasoningEffort != "high" {
		t.Fatalf("思考深度应落库: %+v", created)
	}
	if created.AuthScheme != AuthXAPIKey || created.OutputLimitParam != OutputLimitMaxTokens {
		t.Fatalf("请求画像应按协议缺省落库: %+v", created)
	}
	if _, err := s.CreateProvider(ctx, keyed); !errors.Is(err, ErrConflict) {
		t.Fatalf("重复新建应 ErrConflict，got %v", err)
	}
	// 显示名称不区分大小写唯一：新建、改名撞上已有名称都是 ErrConflict，且说明是名称冲突
	other := keyed
	other.Code, other.DisplayName = "other", " 主力 "
	if _, err := s.CreateProvider(ctx, other); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "显示名称") {
		t.Fatalf("同名新建应 ErrConflict（名称冲突），got %v", err)
	}
	other.DisplayName = "备用"
	if _, err := s.CreateProvider(ctx, other); err != nil {
		t.Fatalf("不同名应可新建: %v", err)
	}
	other.KeepExistingKey, other.DisplayName = true, "主力"
	if _, err := s.UpdateProvider(ctx, other); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "显示名称") {
		t.Fatalf("改名撞上已有名称应 ErrConflict，got %v", err)
	}
	if deleted, err := s.DeleteProvider(ctx, "other"); err != nil || deleted.Code != "other" || deleted.DisplayName != "备用" {
		t.Fatalf("删除应返回被删的那一行（操作审计据此说清删的是谁）: %+v, %v", deleted, err)
	}
	return keyed
}

// checkProviderUpdate：更新落下协商出的鉴权方式、归一 Base URL、改思考深度并保留已存密钥；
// 更新、删除不存在的都包装 pgx.ErrNoRows。
func checkProviderUpdate(ctx context.Context, t *testing.T, s *Store, keyed ProviderParams) {
	update := keyed
	update.KeepExistingKey, update.EncryptedAPIKey, update.APIKeyLast4 = true, nil, ""
	update.ReasoningEffort = "max"
	update.AuthScheme = AuthBearer
	update.BaseURL = "https://api.example.com/v1/messages/"
	updated, err := s.UpdateProvider(ctx, update)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.AuthScheme != AuthBearer || updated.BaseURL != "https://api.example.com" {
		t.Fatalf("协商出的鉴权方式应落库、Base URL 应归一: %+v", updated)
	}
	if updated.ReasoningEffort != "max" || string(updated.EncryptedAPIKey) != "sealed" {
		t.Fatalf("更新应改思考深度、保留已存密钥: %+v", updated)
	}
	ghost := update
	ghost.Code = "ghost"
	if _, err := s.UpdateProvider(ctx, ghost); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("更新不存在应包装 ErrNoRows，got %v", err)
	}

	if _, err := s.DeleteProvider(ctx, "ghost"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("删除不存在应包装 ErrNoRows，got %v", err)
	}
}

// checkPoolMembers：模型池的角色与顺位校验（非法角色、同一 provider 重复、顺位不从 1 起或留空档
// 都是 ErrInvalid）；合法写入可读回；清空返回被清掉的成员，池已空时再清返回空。
func checkPoolMembers(ctx context.Context, t *testing.T, s *Store) {
	if _, err := s.SetPool(ctx, "whatever", []PoolMemberParams{{ProviderCode: "keyed", Tier: 1}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("非法角色应 ErrInvalid，got %v", err)
	}
	if _, err := s.SetPool(ctx, "planner", []PoolMemberParams{{ProviderCode: "keyed", Tier: 1}, {ProviderCode: "keyed", Tier: 2}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("同一 provider 重复应 ErrInvalid，got %v", err)
	}
	if _, err := s.SetPool(ctx, "planner", []PoolMemberParams{{ProviderCode: "keyed", Tier: 0}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("顺位必须从 1 开始，got %v", err)
	}
	if _, err := s.SetPool(ctx, "planner", []PoolMemberParams{{ProviderCode: "keyed", Tier: 2}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("顺位中间留空档应 ErrInvalid（移走一名成员后，后面的要往前补上），got %v", err)
	}
	if _, err := s.SetPool(ctx, "planner", []PoolMemberParams{{ProviderCode: "keyed", Tier: 1}}); err != nil {
		t.Fatalf("合法角色: %v", err)
	}
	members, err := s.ListPoolMembers(ctx)
	if err != nil || len(members) != 1 || members[0].Role != "planner" || members[0].ProviderCode != "keyed" {
		t.Fatalf("池成员回读不对: %+v, %v", members, err)
	}
	removed, err := s.ClearPool(ctx, "planner")
	if err != nil || len(removed) != 1 || removed[0].Role != "planner" || removed[0].ProviderCode != "keyed" || removed[0].Tier != 1 {
		t.Fatalf("清空应返回被清掉的成员: %+v, %v", removed, err)
	}
	if members, err = s.ListPoolMembers(ctx); err != nil || len(members) != 0 {
		t.Fatalf("清空后应无成员: %+v, %v", members, err)
	}
	if removed, err = s.ClearPool(ctx, "planner"); err != nil || len(removed) != 0 {
		t.Fatalf("池已空时再清应返回空（什么都没清掉）: %+v, %v", removed, err)
	}
}

// TestRetrievalModel_SingleRow 锁定检索模型配置行的语义：无行 = 全部出厂默认（零值不算错）；
// upsert 插入或整行更新（含地址与模型名）；清除只清密钥、保留地址与模型名（用户不必为
// 「临时停用语义检索」丢掉填好的配置）；密文清空后 HasKey=false。全表至多一行由主键保证。
func TestRetrievalModel_SingleRow(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	if _, err := pool.Exec(ctx, "DELETE FROM retrieval_model"); err != nil {
		t.Fatalf("清理: %v", err)
	}

	row, err := store.GetRetrievalModel(ctx)
	if err != nil {
		t.Fatalf("未配置应返回零值而非错误: %v", err)
	}
	if row.HasKey() {
		t.Fatalf("未配置应无密钥: %+v", row)
	}

	if _, err = store.UpsertRetrievalModel(ctx, RetrievalParams{
		BaseURL: "https://gw.example.com", EmbeddingModel: "embed-x", RerankModel: "rerank-x",
		EncryptedAPIKey: []byte("sealed-1"), APIKeyLast4: "1234",
	}); err != nil {
		t.Fatal(err)
	}
	row, err = store.GetRetrievalModel(ctx)
	if err != nil || !row.HasKey() || row.APIKeyLast4 != "1234" || row.BaseURL != "https://gw.example.com" {
		t.Fatalf("首次保存后应可读回整行: %+v err=%v", row, err)
	}

	if _, err = store.UpsertRetrievalModel(ctx, RetrievalParams{
		BaseURL: "https://other.example.com", EmbeddingModel: "embed-y", RerankModel: "rerank-y",
		EncryptedAPIKey: []byte("sealed-2"), APIKeyLast4: "5678",
	}); err != nil {
		t.Fatal(err)
	}
	row, err = store.GetRetrievalModel(ctx)
	if err != nil || row.BaseURL != "https://other.example.com" || string(row.EncryptedAPIKey) != "sealed-2" {
		t.Fatalf("更换应整行更新: %+v err=%v", row, err)
	}

	// KeepExistingKey：保留已存密文（编辑表单不重填密钥即保留），其余字段照常更新；
	// 行不存在时（无密钥可保留）落空密文，HasKey=false。
	if _, err = store.UpsertRetrievalModel(ctx, RetrievalParams{
		BaseURL: "https://kept.example.com", EmbeddingModel: "embed-z",
		EncryptedAPIKey: []byte("sealed-2"), APIKeyLast4: "5678",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.UpsertRetrievalModel(ctx, RetrievalParams{
		BaseURL: "https://kept2.example.com", EmbeddingModel: "embed-z2",
		KeepExistingKey: true,
	}); err != nil {
		t.Fatalf("KeepExistingKey: %v", err)
	}
	if row, err = store.GetRetrievalModel(ctx); err != nil {
		t.Fatal(err)
	}
	if string(row.EncryptedAPIKey) != "sealed-2" || row.APIKeyLast4 != "5678" {
		t.Fatalf("KeepExistingKey 应保留已存密文: %+v", row)
	}
	if row.BaseURL != "https://kept2.example.com" || row.EmbeddingModel != "embed-z2" {
		t.Fatalf("KeepExistingKey 其余字段应照常更新: %+v", row)
	}

	// 清除只清密钥，保留配置；本就没有密钥时回 false（什么都没清掉）
	for i := 0; i < 2; i++ {
		cleared, err := store.ClearRetrievalKey(ctx)
		if err != nil {
			t.Fatalf("第 %d 次清除: %v", i+1, err)
		}
		if cleared != (i == 0) {
			t.Fatalf("第 %d 次清除应回 %v，得 %v", i+1, i == 0, cleared)
		}
	}
	if row, err = store.GetRetrievalModel(ctx); err != nil || row.HasKey() {
		t.Fatalf("清除后应无密钥: %+v err=%v", row, err)
	}
	if row.BaseURL != "https://kept2.example.com" || row.EmbeddingModel != "embed-z2" {
		t.Fatalf("清除应保留地址与模型名: %+v", row)
	}
}

// TestRetrievalModel_KeepDoesNotResurrectClearedKey：不重填密钥的保存（KeepExistingKey）与清除
// 并发时，保留的必须是保存落定那一刻行上的密钥，而不是语句开始时读到的快照——否则清除先提交、
// 保存后拿到行锁，会把操作者刚清除的密钥写回，语义检索继续用它。
func TestRetrievalModel_KeepDoesNotResurrectClearedKey(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	if _, err := pool.Exec(ctx, "DELETE FROM retrieval_model"); err != nil {
		t.Fatalf("清理: %v", err)
	}
	if _, err := store.UpsertRetrievalModel(ctx, RetrievalParams{
		BaseURL: "https://gw.example.com", EncryptedAPIKey: []byte("sealed-old"), APIKeyLast4: "0000",
	}); err != nil {
		t.Fatal(err)
	}

	// 清除方先锁住行：保存的语句此时开始（快照里还有旧密钥），在行锁上排队
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM retrieval_model WHERE id = true FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	saved := make(chan error, 1)
	go func() {
		_, err := store.UpsertRetrievalModel(ctx, RetrievalParams{BaseURL: "https://edited.example.com", KeepExistingKey: true})
		saved <- err
	}()
	waitForLockWait(ctx, t, pool)
	if _, err := tx.Exec(ctx, `UPDATE retrieval_model SET encrypted_api_key = '', api_key_last4 = '' WHERE id = true`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-saved; err != nil {
		t.Fatalf("保存: %v", err)
	}

	row, err := store.GetRetrievalModel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if row.HasKey() || row.APIKeyLast4 != "" {
		t.Fatalf("已清除的密钥不得被写回: %+v", row)
	}
	if row.BaseURL != "https://edited.example.com" {
		t.Fatalf("保存的其余字段应生效: %+v", row)
	}
}

// waitForLockWait 等到库里有一条语句在等锁（并发测试的交错点）。
func waitForLockWait(ctx context.Context, t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("等待并发语句进入锁等待超时")
}
