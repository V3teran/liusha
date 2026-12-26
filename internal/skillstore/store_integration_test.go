//go:build integration

package skillstore

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/builtin"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/override"
)

func newSkillStore(t *testing.T) *Store {
	t.Helper()
	return New(dbtest.NewPgPool(t))
}

func sampleSkill() Skill {
	return Skill{Code: "my-skill", Category: "vuln", Name: "我的技能", Description: "说明", Body: "正文", Enabled: true}
}

// byCode 从清单里找出一个技能行。
func byCode(t *testing.T, s *Store, code string) Record {
	t.Helper()
	rows, err := s.List(t.Context())
	require.NoError(t, err)
	for _, r := range rows {
		if r.Code == code {
			return r
		}
	}
	t.Fatalf("清单里没有 %s", code)
	return Record{}
}

// 自建技能的生命周期：Create 校验标识与分类、重名拒收（ErrConflict）→ Update 在锁行事务内
// 按当前内容计算、fn 报错原值不变 → 删除自建技能直接删行。
func TestStore_CustomSkillLifecycle(t *testing.T) {
	ctx := t.Context()
	s := newSkillStore(t)

	// 新建：写入并回读。
	rec, err := s.Create(ctx, sampleSkill())
	require.NoError(t, err)
	assert.Equal(t, "my-skill", rec.Code)
	assert.False(t, rec.IsBuiltin)
	assert.Nil(t, rec.SeedHash, "自建没有出厂基线")

	// 重名拒收。
	_, err = s.Create(ctx, sampleSkill())
	require.ErrorIs(t, err, ErrConflict)

	// 新建前的校验（ValidateNew，接口层先调它再 Create）：标识、分类、正文任一不合法都拒收。
	for name, bad := range map[string]func(*Skill){
		"标识非法": func(sk *Skill) { sk.Code = "Bad_Code" },
		"分类为空": func(sk *Skill) { sk.Category = "" },
		"正文为空": func(sk *Skill) { sk.Body = " " },
	} {
		sk := sampleSkill()
		bad(&sk)
		if err := ValidateNew(sk); !errors.Is(err, override.ErrInvalid) {
			t.Fatalf("%s 应判为非法输入，得 %v", name, err)
		}
	}

	// 更新：fn 读到当前内容，改后回读生效。
	updated, err := s.Update(ctx, "my-skill", func(cur Record) (Content, error) {
		assert.Equal(t, "我的技能", cur.Name, "fn 读到的是当前内容")
		c := ContentOf(cur.Skill)
		c.Name, c.Enabled = "改名后", false
		return c, nil
	})
	require.NoError(t, err)
	assert.Equal(t, "改名后", updated.Name)
	assert.False(t, updated.Enabled)

	// fn 报错：更新回滚，原值不变。
	_, err = s.Update(ctx, "my-skill", func(Record) (Content, error) {
		return Content{}, errors.New("计算失败")
	})
	require.Error(t, err)
	assert.Equal(t, "改名后", byCode(t, s, "my-skill").Name)

	// 删除：自建技能直接删行（调用方事务，与清理引用原子落定）。
	var deleted Record
	require.NoError(t, pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		deleted, err = s.Delete(ctx, tx, "my-skill")
		return err
	}))
	assert.Equal(t, "my-skill", deleted.Code)
	_, err = s.Update(ctx, "my-skill", func(Record) (Content, error) { return Content{}, nil })
	require.ErrorIs(t, err, pgx.ErrNoRows, "删后不再有行")
}

// 内置技能：出厂种子同步进表（SeedHash 记基线）；删除只记删除标记、不删行；恢复按当前出厂
// 内容回来（启用）；改回与出厂相同不算自定义。
func TestStore_BuiltinLifecycle(t *testing.T) {
	ctx := t.Context()
	s := newSkillStore(t)
	require.NotEmpty(t, builtin.Skills())
	code := builtin.Skills()[0].Code

	actions, err := s.SyncBuiltins(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, actions, "首次同步应种下出厂技能")
	seeded := byCode(t, s, code)
	assert.True(t, seeded.IsBuiltin)
	b, _ := builtin.SkillByCode(code)
	require.NotNil(t, seeded.SeedHash)
	assert.Equal(t, SeedHash(b), *seeded.SeedHash)

	// 删除：记删除标记，行还在（出厂同步不再补回）。
	var deleted Record
	require.NoError(t, pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		deleted, err = s.Delete(ctx, tx, code)
		return err
	}))
	assert.True(t, deleted.Deleted)
	assert.True(t, byCode(t, s, code).Deleted)

	// 恢复：按当前出厂内容回来（启用）。
	require.NoError(t, s.Restore(ctx, code))
	restored := byCode(t, s, code)
	assert.False(t, restored.Deleted)
	assert.True(t, restored.Enabled)

	// 编辑后仍不等于出厂：基线保留（改动属于用户层）；改回与出厂相同才回到出厂基线。
	_, err = s.Update(ctx, code, func(cur Record) (Content, error) {
		c := ContentOf(cur.Skill)
		c.Name = "用户改过"
		return c, nil
	})
	require.NoError(t, err)
	edited := byCode(t, s, code)
	require.NotNil(t, edited.SeedHash)
	assert.Equal(t, SeedHash(b), *edited.SeedHash, "非出厂内容的基线保留出厂值")

	_, err = s.Update(ctx, code, func(cur Record) (Content, error) {
		return Defaults(b), nil
	})
	require.NoError(t, err)
	reset := byCode(t, s, code)
	assert.Equal(t, b.Name, reset.Name, "改回出厂内容")
	assert.Equal(t, SeedHash(b), *reset.SeedHash)
}
