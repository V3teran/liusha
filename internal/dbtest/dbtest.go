//go:build integration

// Package dbtest 提供共享的集成测试夹具：本测试进程只用一个 PostgreSQL 容器
// （pgvector/pgvector:pg17），每个用例从模板库复制出一个自己的库——用例之间互不可见，库是
// 复制出来的，不必每个用例起一个容器。迁移用生产同一个迁移器（db.Migrator + 内置迁移）。
//
// 模板库按「迁到了哪个版本」各留一份：最新结构一份，「迁移到指定版本」的夹具用到的每个旧版本
// 各一份（第一次遇到时现迁）。用例的库在用例结束时删掉。
//
// 容器不在用例结束时停：交给 testcontainers 的回收器，在本测试进程退出后统一回收——别关回收器，
// 关了它容器会留到手动清理。
//
// 使用方式：在 *_integration_test.go 中调用 NewPgPool(t)。
package dbtest

import (
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgxvec "github.com/pgvector/pgvector-go/pgx"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/V3teran/liusha/db/migrations"
	"github.com/V3teran/liusha/internal/containertest"
	"github.com/V3teran/liusha/internal/db"
)

// startTimeout 是起容器一次尝试的时限；第一次失败（本机 Docker 偶发抽风）隔一会儿再试一次。
const (
	startTimeout = 3 * time.Minute
	startRetryIn = 3 * time.Second
)

// server 是本测试进程共用的那一个数据库服务。
type server struct {
	// dsn 是维护库的连接串：起容器时建的那个库，测试不用它，只从它连进去建别的库；换掉路径
	// 就是另一个库的连接串。
	dsn       *url.URL
	versions  []uint          // 内置迁移的全部版本，升序；最后一个是最新结构
	templates map[uint]string // 迁到了哪个版本 → 模板库名
	seq       atomic.Uint64   // 用例库的序号
	mu        sync.Mutex      // 模板的建立与复制、用例库的建立都在它下面串行
}

// latest 是内置迁移的最后一个版本。
func (s *server) latest() uint { return s.versions[len(s.versions)-1] }

var (
	sharedOnce sync.Once
	shared     *server
	sharedErr  error
)

// NewPgPool 建一个迁到最新版本的库，返回连着它的 *pgxpool.Pool。连接池随 t 结束关闭，库随 t 结束删除。
func NewPgPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	s := sharedServer(t)
	return s.pool(t, s.clone(t, s.latest()))
}

// NewPgPoolBefore 建一个只迁移到 version 之前的最后一个版本的库（迁移测试用：先按旧结构
// 写入老数据，再用 MigrateTo(version) 只执行被测迁移）。
func NewPgPoolBefore(t *testing.T, version uint) *pgxpool.Pool {
	t.Helper()
	s := sharedServer(t)
	return s.pool(t, s.clone(t, s.versionBefore(version)))
}

// MigrateTo 把库迁移到 version（迁移测试只执行被测迁移：之后新增的迁移改写同一批
// 数据时，不会让早先迁移的测试失效）。
func MigrateTo(t *testing.T, pool *pgxpool.Pool, version uint) {
	t.Helper()
	withMigrator(t, pool, func(m *db.Migrator) error { return m.To(version) })
}

// MigrateUp 把库迁移到最新版本。
func MigrateUp(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	withMigrator(t, pool, func(m *db.Migrator) error {
		_, _, err := m.Up(t.Context())
		return err
	})
}

func withMigrator(t *testing.T, pool *pgxpool.Pool, run func(*db.Migrator) error) {
	t.Helper()
	m, err := db.NewMigrator(pool.Config().ConnConfig.ConnString())
	if err != nil {
		t.Fatalf("创建迁移器失败: %v", err)
	}
	defer func() { _ = m.Close() }()
	if err := run(m); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
}

// sharedServer 交出本进程共用的数据库服务，第一次调用时起容器。
func sharedServer(t *testing.T) *server {
	t.Helper()
	sharedOnce.Do(func() { shared, sharedErr = start() })
	if sharedErr != nil {
		t.Fatalf("%v", sharedErr)
	}
	return shared
}

// start 起容器，记下维护库的连接串与内置迁移的版本表。起不来时此后进程里每个要库的用例都因
// 这同一个错误当场失败，不再各自去起容器。
func start() (*server, error) {
	c, err := startContainer()
	if err != nil {
		return nil, err
	}
	dsn, err := c.ConnectionString(context.Background(), "sslmode=disable")
	if err != nil {
		return nil, fmt.Errorf("获取 dsn 失败: %w", err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return nil, fmt.Errorf("解析 dsn 失败: %w", err)
	}
	versions := migrationVersions()
	if len(versions) == 0 {
		return nil, fmt.Errorf("内置迁移是空的")
	}
	return &server{dsn: u, versions: versions, templates: map[uint]string{}}, nil
}

func startContainer() (*tcpostgres.PostgresContainer, error) {
	run := func(ctx context.Context) (*tcpostgres.PostgresContainer, error) {
		return tcpostgres.Run(ctx, "pgvector/pgvector:pg17",
			tcpostgres.WithDatabase("liusha"),
			tcpostgres.WithUsername("liusha"),
			tcpostgres.WithPassword("liusha"),
			tcpostgres.BasicWaitStrategies())
	}
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
		c, err := containertest.Start(ctx, run)
		cancel()
		if err == nil {
			return c, nil
		}
		if attempt > 1 {
			return nil, fmt.Errorf("启动 postgres 容器失败: %w", err)
		}
		time.Sleep(startRetryIn)
	}
}

// migrationVersions 是内置迁移的版本号，升序。
func migrationVersions() []uint {
	names, err := fs.Glob(migrations.FS, "*.up.sql")
	if err != nil {
		panic(fmt.Sprintf("列出迁移文件失败: %v", err))
	}
	out := make([]uint, 0, len(names))
	for _, name := range names {
		num, _, _ := strings.Cut(name, "_")
		v, err := strconv.ParseUint(num, 10, 64)
		if err != nil {
			panic(fmt.Sprintf("迁移文件名不合法 %s: %v", name, err))
		}
		out = append(out, uint(v))
	}
	slices.Sort(out)
	return out
}

// versionBefore 返回内置迁移中小于 version 的最大版本号（0 = 没有更早的迁移，库该是空的）。
func (s *server) versionBefore(version uint) uint {
	i, _ := slices.BinarySearch(s.versions, version)
	if i == 0 {
		return 0
	}
	return s.versions[i-1]
}

// clone 从迁到 version 的模板库复制出一个新库，返回它的连接串。这个版本还没有模板时先建一份
// （空库，再迁到 version）。
func (s *server) clone(t *testing.T, version uint) *url.URL {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	tpl, ok := s.templates[version]
	if !ok {
		tpl = fmt.Sprintf("tpl_%d", version)
		s.createDatabase(t, tpl, "")
		if version > 0 {
			s.migrateTo(t, tpl, version)
		}
		s.templates[version] = tpl
	}
	name := fmt.Sprintf("t%d_%s", s.seq.Add(1), databaseSuffix(t.Name()))
	s.createDatabase(t, name, tpl)
	return s.database(name)
}

// createDatabase 建一个库，from 非空时以它为模板。复制要求模板上没有别的连接：先断掉它们。
func (s *server) createDatabase(t *testing.T, name, from string) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, s.dsn.String())
	if err != nil {
		t.Fatalf("连维护库建 %s: %v", name, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if from != "" {
		if _, err := conn.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1`, from); err != nil {
			t.Fatalf("断开 %s 上的连接: %v", from, err)
		}
	}
	stmt := fmt.Sprintf("CREATE DATABASE %s", pgx.Identifier{name}.Sanitize())
	if from != "" {
		stmt += " TEMPLATE " + pgx.Identifier{from}.Sanitize()
	}
	// 刚迁完的模板，它最后一个会话的收尾有时慢半拍：等到它走了再复制
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err = conn.Exec(ctx, stmt)
		if err == nil {
			return
		}
		if !strings.Contains(err.Error(), "is being accessed by other users") || time.Now().After(deadline) {
			t.Fatalf("建库 %s: %v", name, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// migrateTo 用生产的迁移器把库迁到 version。
func (s *server) migrateTo(t *testing.T, name string, version uint) {
	t.Helper()
	m, err := db.NewMigrator(s.database(name).String())
	if err != nil {
		t.Fatalf("创建迁移器失败: %v", err)
	}
	defer func() { _ = m.Close() }()
	if err := m.To(version); err != nil {
		t.Fatalf("把模板库 %s 迁到 %d: %v", name, version, err)
	}
}

// database 是这个库的连接串。
func (s *server) database(name string) *url.URL {
	u := *s.dsn
	u.Path = "/" + name
	return &u
}

// pool 连上库：连接池随 t 结束关闭，之后库随 t 结束删除（清理按登记的倒序跑，先关池的那条后登记）。
func (s *server) pool(t *testing.T, dsn *url.URL) *pgxpool.Pool {
	t.Helper()
	name := strings.TrimPrefix(dsn.Path, "/")
	t.Cleanup(func() { s.drop(t, name) })

	cfg, err := pgxpool.ParseConfig(dsn.String())
	if err != nil {
		t.Fatalf("解析 dsn 失败: %v", err)
	}
	// 与生产 db.NewPgPool 一致：每条连接注册 pgvector 类型（corpus.embedding 扫描用）。
	// 注册失败不致命——迁移建 vector 扩展前的连接仍可用（降级文本协议），对齐生产语义。
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_ = pgxvec.RegisterTypes(ctx, conn)
		return nil
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("创建 pgxpool 失败: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// drop 删掉用例的库。删不掉只是多占一点盘（容器随进程回收），不叫用例失败。
// 上下文不能取 t.Context()：它在测试函数返回时（Cleanup 执行之前）就已取消，
// 拿它连库必然立刻失败，用例库从未真正删过。
func (s *server) drop(t *testing.T, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second) //nolint:usetesting // t.Context() 在 Cleanup 执行前已被取消，拿它删库必然失败
	defer cancel()
	conn, err := pgx.Connect(ctx, s.dsn.String())
	if err != nil {
		t.Logf("连维护库删 %s: %v", name, err)
		return
	}
	defer func() { _ = conn.Close(ctx) }()
	// WITH (FORCE)：用例自己开的连接此刻多半还开着，断掉它们再删
	if _, err := conn.Exec(ctx, fmt.Sprintf("DROP DATABASE %s WITH (FORCE)", pgx.Identifier{name}.Sanitize())); err != nil {
		t.Logf("删库 %s: %v", name, err)
	}
}

// unsafeName 是库名里不能出现的字符（只留字母、数字与下划线）。
var unsafeName = regexp.MustCompile(`[^A-Za-z0-9]+`)

// databaseSuffix 把用例名收成库名能带的一段：看库名认得出它是谁的。
func databaseSuffix(name string) string {
	s := strings.Trim(unsafeName.ReplaceAllString(name, "_"), "_")
	if len(s) > 48 {
		s = s[:48]
	}
	return s
}

// AssertCountZero 断言一条计数查询的结果是 0。数的是迁移自己建的会话级对象（pg_temp 里的函数）时，
// 查了就走会误判：迁移器的连接虽已断开，服务端的会话在负载高时要过一会儿才收尾，收尾之前它的临时
// 对象在系统表里别的会话也看得到。等到上限还没有归零，才算真的留下。
func AssertCountZero(t *testing.T, pool *pgxpool.Pool, query string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		if err := pool.QueryRow(t.Context(), query).Scan(&n); err != nil {
			t.Fatalf("数残留对象（%s）: %v", query, err)
		}
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("迁移用的会话级对象不应留在库里（%s），得 %d 个", query, n)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// SeedAssignment 插入一条最小 assignment 并返回其 id，供需要 task 外键归属的测试复用。
func SeedAssignment(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var id string
	err := pool.QueryRow(t.Context(),
		`INSERT INTO assignment (source, title) VALUES ('direct', 'test') RETURNING id`).Scan(&id)
	if err != nil {
		t.Fatalf("seed assignment: %v", err)
	}
	return id
}

// SeedTask 以给定 id 插入一个最小的进行中任务（连同它所属的 assignment），供以任务为外键的
// 数据（探索图、审计链、发现……）直接落库的测试复用。只写任务行，不建根目标——需要完整
// 任务语义的测试走 task.Store.Create。
//
// 迁移测试会在只迁到某个版本（可能早于 task.sandbox 出现）的库上调用它：沙盒列按库里有没有
// 决定写不写（最新结构上它是 NOT NULL，旧结构里根本不存在这一列）。
func SeedTask(t *testing.T, pool *pgxpool.Pool, id string) {
	t.Helper()
	var hasSandbox bool
	if err := pool.QueryRow(t.Context(), `
		SELECT EXISTS (SELECT 1 FROM information_schema.columns
		               WHERE table_schema = 'public' AND table_name = 'task' AND column_name = 'sandbox')`,
	).Scan(&hasSandbox); err != nil {
		t.Fatalf("查询 task.sandbox 是否存在: %v", err)
	}
	sql := `INSERT INTO task (id, assignment_id, goal) VALUES ($1::uuid, $2::uuid, 'test')`
	if hasSandbox {
		sql = `INSERT INTO task (id, assignment_id, goal, sandbox) VALUES ($1::uuid, $2::uuid, 'test', 'main')`
	}
	if _, err := pool.Exec(t.Context(), sql, id, SeedAssignment(t, pool)); err != nil {
		t.Fatalf("seed task %s: %v", id, err)
	}
}
