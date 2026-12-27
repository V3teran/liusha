package skillstore

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/builtin"
	"github.com/V3teran/liusha/internal/override"
)

// newClosedPool 构造一个立刻关闭的连接池：pgxpool.New 只解析连接串不建立连接，
// Close 之后所有读写都确定性地以「池已关闭」失败——用来走持久化方法的错误分支，
// 不依赖环境里有没有真实数据库。
func newClosedPool(t *testing.T) *Store {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://liusha:liusha@127.0.0.1:1/liusha")
	require.NoError(t, err)
	pool.Close()
	return &Store{pool: pool}
}

// 关掉的池上读、写、改都立刻失败：错误带着底层原因，Create 不把它误判成重名冲突。
func TestClosedStore_ListCreateUpdateFail(t *testing.T) {
	ctx := t.Context()
	s := newClosedPool(t)

	_, err := s.List(ctx)
	require.Error(t, err, "关掉的池上 List 必然失败")

	_, err = s.Create(ctx, Skill{Code: "x", Category: "vuln", Name: "n", Body: "b"})
	require.Error(t, err, "关掉的池上 Create 必然失败")
	require.NotErrorIs(t, err, ErrConflict, "连不上库不是标识冲突")

	_, err = s.Update(ctx, "any-skill", func(Record) (Content, error) { return Content{}, nil })
	require.Error(t, err, "关掉的池上 Update 开不起事务")
}

// Update 在关掉的池上开不起事务：fn 一次都不会被调用。
func TestClosedStore_UpdateFailsWithoutCallingFn(t *testing.T) {
	s := newClosedPool(t)
	called := false
	_, err := s.Update(t.Context(), "any-skill", func(Record) (Content, error) {
		called = true
		return Content{}, nil
	})
	require.Error(t, err)
	assert.False(t, called, "事务都开不起来，fn 不会被调用")
}

// Restore 只对出厂还在的内置技能有效：查不到出厂技能时直接返回 ErrNoRows，
// 连数据库都不会被触到（Store 的 pool 为 nil 也一样）。
func TestStore_RestoreUnknownCodeIsErrNoRows(t *testing.T) {
	err := (&Store{}).Restore(t.Context(), "no-such-skill")
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

// Validate 校验可修改字段：名称与正文都不可为空（纯空白也算空），合法内容通过，
// 两处问题一次说清。
func TestValidate_RequiresNameAndBody(t *testing.T) {
	c := Content{Name: "名称", Description: "说明", Body: "正文", Enabled: true}
	require.NoError(t, Validate(c))

	noName := c
	noName.Name = "   "
	err := Validate(noName)
	require.ErrorIs(t, err, override.ErrInvalid)
	assert.Contains(t, err.Error(), "名称不能为空")

	noBody := c
	noBody.Body = " "
	err = Validate(noBody)
	require.ErrorIs(t, err, override.ErrInvalid)
	assert.Contains(t, err.Error(), "正文不能为空")

	err = Validate(Content{})
	require.ErrorIs(t, err, override.ErrInvalid)
	assert.Contains(t, err.Error(), "名称不能为空")
	assert.Contains(t, err.Error(), "正文不能为空")
}

// ValidateNew 校验新建自建技能的标识与分类：标识须为小写字母、数字与连字符（字母或数字
// 开头，1–64 位），分类不可为空，字段本身走同一套 Validate。
func TestValidateNew_ChecksCodeAndCategory(t *testing.T) {
	ok := Skill{Code: "my-skill-1", Category: "vuln", Name: "n", Body: "b"}
	require.NoError(t, ValidateNew(ok))
	require.NoError(t, ValidateNew(Skill{Code: "1abc", Category: "vuln", Name: "n", Body: "b"}), "数字开头合法")

	for name, bad := range map[string]func(*Skill){
		"大写与下划线": func(s *Skill) { s.Code = "Bad_Code" },
		"空标识":    func(s *Skill) { s.Code = "" },
		"连字符开头":  func(s *Skill) { s.Code = "-abc" },
		"超长标识":   func(s *Skill) { s.Code = strings.Repeat("a", 65) },
		"分类为空":   func(s *Skill) { s.Category = " " },
		"名称为空":   func(s *Skill) { s.Name = "" },
		"正文为空":   func(s *Skill) { s.Body = "" },
	} {
		sk := ok
		bad(&sk)
		err := ValidateNew(sk)
		require.ErrorIs(t, err, override.ErrInvalid, "%s 应判为非法", name)
	}
}

// Schema 由 Content 的字段推导（全部可自定义）；Defaults 是内置技能的出厂内容（出厂即
// 启用，自身合法）；SeedHash 与 Skill.Hash 同一算式；ContentOf 取可修改部分。
func TestContentHelpers(t *testing.T) {
	b, ok := builtin.SkillByCode(builtin.Skills()[0].Code)
	require.True(t, ok)

	def := Defaults(b)
	assert.Equal(t, b.Name, def.Name)
	assert.Equal(t, b.Description, def.Description)
	assert.Equal(t, b.Body, def.Body)
	assert.True(t, def.Enabled, "出厂即启用")
	require.NoError(t, Validate(Defaults(b)), "出厂内容自身必须合法")

	schema := Schema()
	for _, want := range []string{"name", "description", "body", "enabled"} {
		f, found := schema[want]
		require.True(t, found, "Schema 含字段 %s", want)
		assert.Equal(t, override.Replace, f.Kind, "%s 是整值替换字段", want)
	}

	sk := Skill{Code: "c", Category: "vuln", Name: b.Name, Description: b.Description, Body: b.Body, Enabled: false}
	assert.Equal(t, b.Name, ContentOf(sk).Name)
	assert.False(t, ContentOf(sk).Enabled, "ContentOf 连 Enabled 一起取，自定义表才管不到它")

	assert.Equal(t, SeedHash(b), sk.Hash(), "当前内容与出厂相同时哈希相等")
	edited := sk
	edited.Name = "改过"
	assert.NotEqual(t, SeedHash(b), edited.Hash(), "内容不同哈希不同")
}
