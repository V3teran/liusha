//go:build integration

package dbtest

import (
	"context"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/embedding"
)

const migration0270 uint = 270

// 迁移 0270：知识条目记下向量是哪个模型算的。存量向量归给迁移时生效的向量模型（配置空 = 出厂
// 默认，与 embedding 的出厂默认同名）；没有向量的条目不记模型；此后向量与模型名同空同有。
func TestMigration0270_CorpusEmbeddingModel(t *testing.T) {
	ctx := context.Background()
	vec := "[" + strings.TrimSuffix(strings.Repeat("0.1,", 1024), ",") + "]"
	for _, tc := range []struct {
		name       string
		configured string // retrieval_model.embedding_model；"-" = 没有配置行
		want       string
	}{
		{"未配置取出厂默认", "-", embedding.EmbeddingModelName},
		{"配置留空取出厂默认", "", embedding.EmbeddingModelName},
		{"自定义模型", "embed-x", "embed-x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewPgPoolBefore(t, migration0270)
			if tc.configured != "-" {
				if _, err := pool.Exec(ctx, `INSERT INTO retrieval_model (id, encrypted_api_key, embedding_model)
					VALUES (true, '\x00', $1)`, tc.configured); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := pool.Exec(ctx, `INSERT INTO corpus (title, content, source, content_hash, embedding)
				VALUES ('有向量', 'a', 'expert', 'h-a', $1::vector), ('无向量', 'b', 'expert', 'h-b', NULL)`, vec); err != nil {
				t.Fatal(err)
			}

			MigrateTo(t, pool, migration0270)

			got := map[string]*string{}
			rows, err := pool.Query(ctx, `SELECT title, embedding_model FROM corpus`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var title string
				var model *string
				if err := rows.Scan(&title, &model); err != nil {
					t.Fatal(err)
				}
				got[title] = model
			}
			rows.Close()
			if m := got["有向量"]; m == nil || *m != tc.want {
				t.Fatalf("存量向量应归给 %q，得 %v", tc.want, m)
			}
			if got["无向量"] != nil {
				t.Fatalf("没有向量的条目不记模型，得 %q", *got["无向量"])
			}
			// 向量与模型名同空同有
			if _, err := pool.Exec(ctx, `UPDATE corpus SET embedding_model = NULL WHERE title = '有向量'`); err == nil {
				t.Fatal("有向量却没有模型名应被拒")
			}
			if _, err := pool.Exec(ctx, `UPDATE corpus SET embedding_model = 'm' WHERE title = '无向量'`); err == nil {
				t.Fatal("没有向量却有模型名应被拒")
			}
		})
	}
}
