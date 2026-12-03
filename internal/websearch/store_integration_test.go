//go:build integration

package websearch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/dbtest"
)

type prefixDecrypter struct{}

func (prefixDecrypter) Decrypt(sealed []byte) (string, error) {
	s := string(sealed)
	if !strings.HasPrefix(s, "sealed:") {
		return "", errors.New("坏密文")
	}
	return strings.TrimPrefix(s, "sealed:"), nil
}

// TestStorePostgres 锁定搜索服务表的读写语义：新建排在最后、修改时密钥的保留与清除、重排必须
// 恰好列出全部服务、启用判定与装配时的密钥解密；库表 CHECK 与 Protocols 一一对应。
func TestStorePostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	if _, err := pool.Exec(ctx, "DELETE FROM web_search_service"); err != nil {
		t.Fatal(err)
	}
	s := NewStore(pool)

	if ok, err := s.AnyEnabled(ctx); err != nil || ok {
		t.Fatalf("空表应未接入：%v %v", ok, err)
	}

	// 库表 CHECK 与 Protocols 一致：每个协议都能落库，不在其中的被拒
	var ids []string
	for _, spec := range Protocols() {
		r, err := s.Create(ctx, Params{Protocol: spec.Protocol, Endpoint: "https://x.test/search", Enabled: true,
			EncryptedAPIKey: []byte("sealed:k-" + string(spec.Protocol)), APIKeyLast4: "last"})
		if err != nil {
			t.Fatalf("协议 %s 应能落库：%v", spec.Protocol, err)
		}
		ids = append(ids, r.ID)
	}
	if _, err := s.Create(ctx, Params{Protocol: "bing", Endpoint: "https://x.test"}); err == nil {
		t.Fatal("协议不在 Protocols 里应被库约束拒绝")
	}
	list, _ := s.List(ctx)
	if len(list) != 3 || list[0].Position != 1 || list[2].Position != 3 || list[0].ID != ids[0] {
		t.Fatalf("新建应依次排在最后：%+v", list)
	}

	// 修改：不重填密钥即保留；清除后为空
	r, err := s.Update(ctx, ids[2], Params{Protocol: ProtocolSearXNG, Endpoint: "http://127.0.0.1:8888/search", Enabled: true, KeepExistingKey: true})
	if err != nil || string(r.EncryptedAPIKey) != "sealed:k-searxng_search" || r.APIKeyLast4 != "last" {
		t.Fatalf("保留密钥：%+v %v", r, err)
	}
	r, err = s.Update(ctx, ids[2], Params{Protocol: ProtocolSearXNG, Endpoint: "http://127.0.0.1:8888/search", Enabled: true})
	if err != nil || r.HasKey() || r.APIKeyLast4 != "" {
		t.Fatalf("清除密钥：%+v %v", r, err)
	}
	if _, err := s.Update(ctx, "00000000-0000-0000-0000-000000000000", Params{Protocol: ProtocolSearXNG, Endpoint: "http://x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在应 ErrNotFound，得 %v", err)
	}

	// 重排：恰好全部才行
	if err := s.Reorder(ctx, ids[:2]); !errors.Is(err, ErrOrderMismatch) {
		t.Fatalf("少列应 ErrOrderMismatch，得 %v", err)
	}
	if err := s.Reorder(ctx, []string{ids[0], ids[0], ids[1]}); !errors.Is(err, ErrOrderMismatch) {
		t.Fatalf("重复应 ErrOrderMismatch，得 %v", err)
	}
	if err := s.Reorder(ctx, []string{ids[2], ids[0], ids[1]}); err != nil {
		t.Fatal(err)
	}
	list, _ = s.List(ctx)
	if list[0].ID != ids[2] || list[1].ID != ids[0] || list[2].ID != ids[1] {
		t.Fatalf("重排后顺序不对：%v", []string{list[0].ID, list[1].ID, list[2].ID})
	}

	// 装配：只取启用的、按顺序、解开密钥；解不开的跳过并报出
	if _, err := s.Update(ctx, ids[0], Params{Protocol: ProtocolTavily, Endpoint: "https://api.tavily.com/search", Enabled: false, KeepExistingKey: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE web_search_service SET encrypted_api_key = 'garbage' WHERE id = $1", ids[1]); err != nil {
		t.Fatal(err)
	}
	svcs, err := s.Services(ctx, prefixDecrypter{})
	if err == nil || len(svcs) != 1 || svcs[0].ID != ids[2] || svcs[0].APIKey != "" {
		t.Fatalf("装配：svcs=%+v err=%v", svcs, err)
	}
	if ok, _ := s.AnyEnabled(ctx); !ok {
		t.Fatal("有启用的服务应判为已接入")
	}

	for _, id := range ids {
		if err := s.Delete(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Delete(ctx, ids[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("重复删除应 ErrNotFound，得 %v", err)
	}
}
