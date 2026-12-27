//go:build integration

package skillstore

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/builtin"
	"github.com/V3teran/liusha/internal/dbtest"
)

// deleteSkill 在调用方事务里删技能（与正式入口同一口径），返回被删的那一行。
func deleteSkill(t *testing.T, s *Store, code string) (Record, error) {
	t.Helper()
	var rec Record
	err := pgx.BeginFunc(t.Context(), s.pool, func(tx pgx.Tx) error {
		var err error
		rec, err = s.Delete(t.Context(), tx, code)
		return err
	})
	return rec, err
}

// firstBuiltinSkill 取出厂技能清单的第一项。
func firstBuiltinSkill() builtin.Skill {
	return builtin.Skills()[0]
}

// 删除不存在的技能（含把已删除的内置技能再删一次）返回 ErrNoRows，删不到东西就明说。
func TestStore_DeleteMissingSkillIsErrNoRows(t *testing.T) {
	ctx := t.Context()
	s := newSkillStore(t)

	_, err := deleteSkill(t, s, "no-such-skill")
	require.ErrorIs(t, err, pgx.ErrNoRows, "自建的没这一行")

	code := firstBuiltinSkill().Code
	_, err = s.SyncBuiltins(ctx)
	require.NoError(t, err)
	_, err = deleteSkill(t, s, code)
	require.NoError(t, err, "先把内置技能删成删除标记")

	_, err = deleteSkill(t, s, code)
	require.ErrorIs(t, err, pgx.ErrNoRows, "已是删除标记的内置技能删不了第二次")
}

// 新建自建技能不能占用内置技能的标识：自建与内置同 code 只有一行，占用即冲突（409）。
func TestStore_CreateCannotTakeBuiltinCode(t *testing.T) {
	s := newSkillStore(t)
	_, err := s.SyncBuiltins(t.Context())
	require.NoError(t, err)
	b := firstBuiltinSkill()

	_, err = s.Create(t.Context(), Skill{Code: b.Code, Category: b.Category, Name: "冒名", Body: "正文"})
	require.ErrorIs(t, err, ErrConflict)
}

// 读不动的行让 List 报错而不是带出残缺数据：把 enabled 清成 NULL（列允许后），
// 统一扫描点 scan 读不回布尔即失败。
func TestStore_ListScanFailureSurfacesAsError(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	s := New(pool)
	_, err := s.SyncBuiltins(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, mustList(t, s), "先有行再谈扫不动")

	_, err = pool.Exec(ctx, "ALTER TABLE skill ALTER COLUMN enabled DROP NOT NULL")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, "UPDATE skill SET enabled = NULL")
	require.NoError(t, err)

	_, err = s.List(ctx)
	require.Error(t, err, "NULL 的 enabled 扫不进布尔字段，List 应报错")
}

// 写回失败的修改报「修改技能」的错误：给 skill 装一个 UPDATE 即抛错的触发器，
// 在锁行事务里 fn 算出了新内容、写回那一步失败。
func TestStore_UpdatePersistFailureSurfacesAsError(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	s := New(pool)
	_, err := s.SyncBuiltins(ctx)
	require.NoError(t, err)
	b := firstBuiltinSkill()

	_, err = pool.Exec(ctx, `
		CREATE FUNCTION raise_skill_update() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION '测试注入：技能写回失败';
		END $$`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, "CREATE TRIGGER fail_skill_update BEFORE UPDATE ON skill FOR EACH ROW EXECUTE FUNCTION raise_skill_update()")
	require.NoError(t, err)

	_, err = s.Update(ctx, b.Code, func(cur Record) (Content, error) {
		c := ContentOf(cur.Skill)
		c.Name = "改名"
		return c, nil
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "修改技能", "失败点在写回那一步，带出技能标识")
}

// mustList 读全部技能行（前置断言用）。
func mustList(t *testing.T, s *Store) []Record {
	t.Helper()
	rows, err := s.List(t.Context())
	require.NoError(t, err)
	return rows
}
