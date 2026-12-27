//go:build integration

package search

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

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

// 迁移出厂接入三个不要密钥的网页搜索并启用：没配任何密钥也能检索网页；代码检索没有出厂接入。
func TestStoreShippedServices(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	s := NewStore(pool)
	svcs, err := s.Services(ctx, prefixDecrypter{}, TargetWeb)
	if err != nil || len(svcs) != 3 || svcs[0].Protocol != ProtocolSogou || svcs[1].Protocol != Protocol360 || svcs[2].Protocol != ProtocolDuckDuckGo {
		t.Fatalf("出厂的网页搜索：%+v %v", svcs, err)
	}
	if ok, _ := s.AnyEnabled(ctx, TargetCode); ok {
		t.Fatal("代码检索没有出厂接入")
	}
}

// TestStorePostgres 锁定搜索服务表的读写语义：新建排在最后、修改时密钥的保留与清除、代理落库、
// 重排必须恰好列出全部服务、按检索对象的启用判定与装配时的密钥解密；库表 CHECK 与 Protocols
// 一一对应。各阶段依次作用在同一份库上：后面的阶段改的是新建阶段建出的那些行。
func TestStorePostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	if _, err := pool.Exec(ctx, "DELETE FROM search_service"); err != nil {
		t.Fatal(err)
	}
	s := NewStore(pool)

	if ok, err := s.AnyEnabled(ctx, TargetWeb); err != nil || ok {
		t.Fatalf("空表应未接入：%v %v", ok, err)
	}

	ids, byProtocol := checkCreateEveryProtocol(ctx, t, s)
	checkUpdateKeyAndProxy(ctx, t, s, byProtocol[ProtocolSearXNG])
	checkReorder(ctx, t, s, ids)
	checkServicesAssembly(ctx, t, pool, s, byProtocol)
	checkDeleteAll(ctx, t, s, ids)
}

// checkCreateEveryProtocol：库表 CHECK 与 Protocols 一致——每个协议都能落库，不在其中的被拒；
// 新建依次排在最后。返回按新建先后的编号与按协议索引的编号。
func checkCreateEveryProtocol(ctx context.Context, t *testing.T, s *Store) (ids []string, byProtocol map[Protocol]string) {
	byProtocol = map[Protocol]string{}
	for _, spec := range Protocols() {
		r, err := s.Create(ctx, Params{Protocol: spec.Protocol, Endpoint: "https://x.test/search", Enabled: true,
			EncryptedAPIKey: []byte("sealed:k-" + string(spec.Protocol)), APIKeyLast4: "last"})
		if err != nil {
			t.Fatalf("协议 %s 应能落库：%v", spec.Protocol, err)
		}
		ids = append(ids, r.ID)
		byProtocol[spec.Protocol] = r.ID
	}
	if _, err := s.Create(ctx, Params{Protocol: "bing", Endpoint: "https://x.test"}); err == nil {
		t.Fatal("协议不在 Protocols 里应被库约束拒绝")
	}
	list, _ := s.List(ctx)
	if len(list) != len(Protocols()) || list[0].Position != 1 || list[0].ID != ids[0] {
		t.Fatalf("新建应依次排在最后：%+v", list)
	}
	return ids, byProtocol
}

// checkUpdateKeyAndProxy：修改时不重填密钥即保留；清除后为空；代理随修改落库；改不存在的
// ErrNotFound。
func checkUpdateKeyAndProxy(ctx context.Context, t *testing.T, s *Store, searx string) {
	r, err := s.Update(ctx, searx, Params{Protocol: ProtocolSearXNG, Endpoint: "http://127.0.0.1:8888/search", Proxy: "socks5://127.0.0.1:1080", Enabled: true, KeepExistingKey: true})
	if err != nil || string(r.EncryptedAPIKey) != "sealed:k-searxng_search" || r.APIKeyLast4 != "last" || r.Proxy != "socks5://127.0.0.1:1080" {
		t.Fatalf("保留密钥、写入代理：%+v %v", r, err)
	}
	r, err = s.Update(ctx, searx, Params{Protocol: ProtocolSearXNG, Endpoint: "http://127.0.0.1:8888/search", Enabled: true})
	if err != nil || r.HasKey() || r.APIKeyLast4 != "" || r.Proxy != "" {
		t.Fatalf("清除密钥与代理：%+v %v", r, err)
	}
	if _, err := s.Update(ctx, "00000000-0000-0000-0000-000000000000", Params{Protocol: ProtocolSearXNG, Endpoint: "http://x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在应 ErrNotFound，得 %v", err)
	}
}

// checkReorder：重排恰好列出全部服务才行（少列、重复都 ErrOrderMismatch）；倒过来排之后按新顺序读回。
func checkReorder(ctx context.Context, t *testing.T, s *Store, ids []string) {
	if err := s.Reorder(ctx, ids[:2]); !errors.Is(err, ErrOrderMismatch) {
		t.Fatalf("少列应 ErrOrderMismatch，得 %v", err)
	}
	if err := s.Reorder(ctx, append([]string{ids[0]}, ids...)[:len(ids)]); !errors.Is(err, ErrOrderMismatch) {
		t.Fatalf("重复应 ErrOrderMismatch，得 %v", err)
	}
	reversed := make([]string, len(ids))
	for i, id := range ids {
		reversed[len(ids)-1-i] = id
	}
	if err := s.Reorder(ctx, reversed); err != nil {
		t.Fatal(err)
	}
	list, _ := s.List(ctx)
	if list[0].ID != reversed[0] || list[len(list)-1].ID != reversed[len(reversed)-1] {
		t.Fatal("重排后顺序不对")
	}
}

// checkServicesAssembly：装配只取检索这种对象的、启用的，按顺序，解开密钥；解不开的跳过并报出。
// 某种检索对象的服务都停用了，按它判为未接入（别的对象的不算）。
func checkServicesAssembly(ctx context.Context, t *testing.T, pool *pgxpool.Pool, s *Store, byProtocol map[Protocol]string) {
	if _, err := s.Update(ctx, byProtocol[ProtocolTavily], Params{Protocol: ProtocolTavily, Endpoint: "https://api.tavily.com/search", Enabled: false, KeepExistingKey: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE search_service SET encrypted_api_key = 'garbage' WHERE id = $1", byProtocol[ProtocolBocha]); err != nil {
		t.Fatal(err)
	}
	web, err := s.Services(ctx, prefixDecrypter{}, TargetWeb)
	if err == nil {
		t.Fatal("解不开的密钥应报出")
	}
	for _, svc := range web {
		if svc.Protocol.Target() != TargetWeb || svc.Protocol == ProtocolTavily || svc.Protocol == ProtocolBocha {
			t.Fatalf("装配了不该装配的服务：%+v", svc)
		}
	}
	if len(web) != 4 || web[0].Protocol != ProtocolDuckDuckGo {
		t.Fatalf("网页检索按重排后的顺序装配：%+v", web)
	}
	code, err := s.Services(ctx, prefixDecrypter{}, TargetCode)
	if err != nil || len(code) != 1 || code[0].APIKey != "k-github_code_search" {
		t.Fatalf("代码检索：%+v %v", code, err)
	}
	if ok, _ := s.AnyEnabled(ctx, TargetCode); !ok {
		t.Fatal("有启用的代码检索服务应判为已接入")
	}
	if _, err := s.Update(ctx, byProtocol[ProtocolGitHubCode], Params{Protocol: ProtocolGitHubCode, Endpoint: "https://api.github.com/search/code", KeepExistingKey: true}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.AnyEnabled(ctx, TargetCode); ok {
		t.Fatal("代码检索的服务都停用了应判为未接入（网页检索的不算）")
	}
}

// checkDeleteAll：删除返回被删的那一行；重复删除 ErrNotFound。
func checkDeleteAll(ctx context.Context, t *testing.T, s *Store, ids []string) {
	for _, id := range ids {
		deleted, err := s.Delete(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if deleted.ID != id || deleted.Protocol == "" || deleted.Endpoint == "" {
			t.Fatalf("删除应返回被删的那一行（操作审计据此说清删的是谁）: %+v", deleted)
		}
	}
	if _, err := s.Delete(ctx, ids[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("重复删除应 ErrNotFound，得 %v", err)
	}
}
