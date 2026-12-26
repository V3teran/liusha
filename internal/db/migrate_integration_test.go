//go:build integration

package db

import (
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/db/migrations"
)

func upFiles(t *testing.T) []string {
	t.Helper()
	names, err := fs.Glob(migrations.FS, "*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	return names
}

func parseVersion(t *testing.T, name string) uint {
	t.Helper()
	num, _, _ := strings.Cut(name, "_")
	v, err := strconv.ParseUint(num, 10, 64)
	if err != nil {
		t.Fatalf("迁移文件名不合法 %s: %v", name, err)
	}
	return uint(v)
}

func currentVersion(t *testing.T, conn *pgx.Conn) (uint, bool) {
	t.Helper()
	var v int64
	var dirty bool
	if err := conn.QueryRow(t.Context(), `SELECT version, dirty FROM schema_migrations`).Scan(&v, &dirty); err != nil {
		t.Fatalf("读 schema_migrations: %v", err)
	}
	return uint(v), dirty
}

// 空库：迁移到最新版本，重复执行是空操作。
func TestMigrate_EmptyDatabase(t *testing.T) {
	ctx := t.Context()
	dsn := startPostgres(t)
	if err := Migrate(ctx, dsn, zerolog.Nop()); err != nil {
		t.Fatalf("首次迁移: %v", err)
	}
	if err := Migrate(ctx, dsn, zerolog.Nop()); err != nil {
		t.Fatalf("重复迁移应为空操作: %v", err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	names := upFiles(t)
	want := parseVersion(t, names[len(names)-1])
	if v, dirty := currentVersion(t, conn); v != want || dirty {
		t.Fatalf("版本 = %d dirty=%v，期望 %d", v, dirty, want)
	}
}

// 存量库：此前由 golang-migrate 命令行工具（postgres 驱动）迁移到倒数第二个版本，
// 版本表格式与其一致；内置迁移器应只补跑最后一个版本。
func TestMigrate_ContinuesFromCommandLineTool(t *testing.T) {
	ctx := t.Context()
	dsn := startPostgres(t)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()

	names := upFiles(t)
	for _, n := range names[:len(names)-1] {
		b, err := fs.ReadFile(migrations.FS, n)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			t.Fatalf("应用 %s: %v", n, err)
		}
	}
	prev := parseVersion(t, names[len(names)-2])
	if _, err := conn.Exec(ctx, `CREATE TABLE schema_migrations (version bigint NOT NULL PRIMARY KEY, dirty boolean NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations VALUES ($1, false)`, int64(prev)); err != nil {
		t.Fatal(err)
	}

	if err := Migrate(ctx, dsn, zerolog.Nop()); err != nil {
		t.Fatalf("接续迁移: %v", err)
	}
	want := parseVersion(t, names[len(names)-1])
	if v, dirty := currentVersion(t, conn); v != want || dirty {
		t.Fatalf("版本 = %d dirty=%v，期望 %d", v, dirty, want)
	}
}

// 上次迁移中途失败（dirty）：拒绝执行并说明原因，不在半成品结构上继续。
func TestMigrate_RefusesDirtyDatabase(t *testing.T) {
	ctx := t.Context()
	dsn := startPostgres(t)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, `CREATE TABLE schema_migrations (version bigint NOT NULL PRIMARY KEY, dirty boolean NOT NULL);
		INSERT INTO schema_migrations VALUES (196, true)`); err != nil {
		t.Fatal(err)
	}
	err = Migrate(ctx, dsn, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Fatalf("dirty 库应拒绝迁移，got %v", err)
	}
}

// SchemaVersion 读库当前的数据库结构版本：空库报「库是否已迁移」的明确错误；迁移到最新后
// 返回版本；dirty 时拒绝（半成品结构不能按某个版本使用）。
func TestSchemaVersion(t *testing.T) {
	ctx := t.Context()
	dsn := startPostgres(t)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// 空库：schema_migrations 不存在，错误说明原因。
	if _, err := SchemaVersion(ctx, pool); err == nil || !strings.Contains(err.Error(), "库是否已迁移") {
		t.Fatalf("空库应报明确错误，got %v", err)
	}

	if err := Migrate(ctx, dsn, zerolog.Nop()); err != nil {
		t.Fatal(err)
	}
	names := upFiles(t)
	want := parseVersion(t, names[len(names)-1])
	if v, err := SchemaVersion(ctx, pool); err != nil || v != want {
		t.Fatalf("SchemaVersion = %d %v，期望 %d", v, err, want)
	}

	// dirty：拒绝读取。
	if _, err := pool.Exec(ctx, `UPDATE schema_migrations SET dirty = true`); err != nil {
		t.Fatal(err)
	}
	_, err = SchemaVersion(ctx, pool)
	if err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Fatalf("dirty 库应拒绝读取，got %v", err)
	}
}

// 升 → 降到基线 → 再升回：down 迁移与 up 一样要能用——把库降回基线（0196）后重新升到
// 最新，不得停在半路（dirty）或报错。
func TestMigrator_RoundTripUpDownUp(t *testing.T) {
	ctx := t.Context()
	dsn := startPostgres(t)
	mg, err := NewMigrator(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mg.Close() }()

	if _, _, err := mg.Up(ctx); err != nil {
		t.Fatalf("升到最新: %v", err)
	}
	head, err := mg.Version()
	if err != nil {
		t.Fatal(err)
	}

	const baseline = 196
	if err := mg.To(baseline); err != nil {
		t.Fatalf("降到基线 %d: %v", baseline, err)
	}
	if v, err := mg.Version(); err != nil || v != baseline {
		t.Fatalf("应在基线 %d，得 %d %v", baseline, v, err)
	}

	if _, _, err := mg.Up(ctx); err != nil {
		t.Fatalf("再升回: %v", err)
	}
	if v, err := mg.Version(); err != nil || v != head {
		t.Fatalf("应回到最新 %d，得 %d %v", head, v, err)
	}
}
