package taskfiles

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakePool 是可控的池：files 里没有的名字按「不在池里」报（配置问题的路径用它触发）。
type fakePool struct {
	names []string
	files map[string]sandbox.Files
}

func (p *fakePool) Names() []string { return p.names }

func (p *fakePool) Files(name string) (sandbox.Files, error) {
	f, ok := p.files[name]
	if !ok {
		return nil, sandbox.ErrNotInPool
	}
	return f, nil
}

// errOnZip / errOnDelete 包住真实文件接口，把一个操作换成报错（单台失败用的）。
type errOnZip struct {
	sandbox.Files
	err error
}

func (f errOnZip) Zip(_ context.Context, _ string, _ io.Writer) error { return f.err }

type errOnDelete struct {
	sandbox.Files
	err error
}

func (f errOnDelete) Delete(_ context.Context, _ string) error { return f.err }

// garbageZipFiles 的打包写出垃圾（落盘的临时包读不出来），模拟盘上损坏。
type garbageZipFiles struct {
	sandbox.Files
}

func (garbageZipFiles) Zip(_ context.Context, _ string, w io.Writer) error {
	_, err := w.Write([]byte("不是 zip"))
	return err
}

// Staging 交回 api 本机的暂存目录（附件包往那里写）。
func TestStaging_ReturnsStagingStore(t *testing.T) {
	f := newFixture(t)
	assert.Same(t, f.staging, f.router.Staging())
}

// 下载通道三种落点：暂存件走 api 本机，批次层的逐台找（在哪台就读哪台），都不在按不存在报。
func TestOpen_RoutesEachPlace(t *testing.T) {
	f := newFixture(t)
	require.NoError(t, f.staging.Write("pending/u1/note.txt", []byte("staged")))

	rc, n, err := f.router.Open(t.Context(), StagingTop+"/pending/u1/note.txt")
	require.NoError(t, err)
	body, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())
	assert.EqualValues(t, len("staged"), n)
	assert.Equal(t, "staged", string(body))

	_, _, err = f.router.Open(t.Context(), StagingTop+"/pending/none.txt")
	require.Error(t, err, "不存在的暂存件应报错")

	f.write(t, "b", asgB+"/notes/x.txt", "loose-b")
	rc, _, err = f.router.Open(t.Context(), asgB+"/notes/x.txt")
	require.NoError(t, err, "批次层散文件在哪台上就在哪台打开")
	require.NoError(t, rc.Close())
	_, _, err = f.router.Open(t.Context(), asgB+"/notes/none.txt")
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

// 任务钉的沙盒已移出配置：下载通道同样原样报出配置问题，不悄悄按批次层去别的台找。
func TestOpen_SandboxNotInPool(t *testing.T) {
	f := newFixture(t)
	f.router.sandbox = func(context.Context, string) (string, error) { return "gone", nil }
	_, _, err := f.router.Open(t.Context(), asgA+"/"+taskA+"/out/x.txt")
	assert.ErrorIs(t, err, sandbox.ErrNotInPool)
}

// 打包三种落点：单个任务目录落在它那台沙盒，暂存目录走 api 本机，哪台都没有的批次目录按不存在报。
func TestZip_RoutesEachPlace(t *testing.T) {
	f := newFixture(t)
	f.write(t, "a", asgA+"/"+taskA+"/out/a.txt", "A")

	buf := &bytes.Buffer{}
	require.NoError(t, f.router.Zip(t.Context(), asgA+"/"+taskA, buf))
	names := zipNames(t, buf)
	assert.Contains(t, names, taskA+"/out/a.txt", "任务目录的包来自它那台沙盒（条目相对所下目录）")

	require.NoError(t, f.staging.Write("pending/u1/note.txt", []byte("staged")))
	buf.Reset()
	require.NoError(t, f.router.Zip(t.Context(), StagingTop+"/pending", buf))
	assert.Contains(t, zipNames(t, buf), "pending/u1/note.txt", "暂存目录的包来自 api 本机")

	buf.Reset()
	err := f.router.Zip(t.Context(), "33333333-3333-4333-8333-333333333333", buf)
	assert.ErrorIs(t, err, fs.ErrNotExist, "哪台都没有的批次目录按不存在报")
}

// 查树问到一台不在池里的沙盒（配置坏了一台的名字）：原样报出，不能悄悄少一台。
func TestTree_PoolErrorSurfaces(t *testing.T) {
	f := newFixture(t)
	realA, err := f.dials.Files("a")
	require.NoError(t, err)
	p := &fakePool{names: []string{"a", "ghost"}, files: map[string]sandbox.Files{"a": realA}}
	r := New(p, f.router.sandbox, f.staging)
	_, _, err = r.Tree(t.Context())
	assert.ErrorIs(t, err, sandbox.ErrNotInPool)
}

// 同一批次目录在几台上都有时并成一项并取最新的修改时间：旧的不顶掉新的（树按它排序展示）。
func TestTree_KeepsNewestModTime(t *testing.T) {
	f := newFixture(t)
	f.write(t, "a", asgA+"/"+taskA+"/out/a.txt", "A")
	f.write(t, "b", asgA+"/"+taskB+"/out/b.txt", "B")
	newer := time.Now()
	older := newer.Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(f.roots["a"], asgA), newer, newer))
	require.NoError(t, os.Chtimes(filepath.Join(f.roots["b"], asgA), older, older))

	entries, _, err := f.router.Tree(t.Context())
	require.NoError(t, err)
	found := false
	for _, e := range entries {
		if e.Path == asgA+"/" {
			found = true
			assert.WithinDuration(t, newer, e.ModTime, time.Minute, "并项应取最新的修改时间")
		}
	}
	assert.True(t, found, "树里应有该批次目录")
}

// 任务钉的沙盒已移出配置：打包与删除同样原样报出配置问题，不悄悄换落点。
func TestZipAndDelete_SandboxNotInPool(t *testing.T) {
	f := newFixture(t)
	f.router.sandbox = func(context.Context, string) (string, error) { return "gone", nil }
	rel := asgA + "/" + taskA
	require.ErrorIs(t, f.router.Zip(t.Context(), rel, io.Discard), sandbox.ErrNotInPool)
	require.ErrorIs(t, f.router.Delete(t.Context(), rel), sandbox.ErrNotInPool)
}

// 读散文件与下载通道问到一台查不了的沙盒：原样报错，不跳过装没看见。
func TestReadAndOpen_PoolErrorSurfaces(t *testing.T) {
	f := newFixture(t)
	p := &fakePool{names: []string{"ghost"}, files: map[string]sandbox.Files{}}
	r := New(p, f.router.sandbox, f.staging)
	_, err := r.Read(t.Context(), "loose.txt")
	require.ErrorIs(t, err, sandbox.ErrNotInPool)
	_, _, err = r.Open(t.Context(), asgA+"/notes/x.txt")
	require.ErrorIs(t, err, sandbox.ErrNotInPool)
}

// 查任务所属沙盒本身失败（不是「任务不存在」）：原样报出，不当作批次层处理。
func TestTaskSandboxLookupFailureSurfaces(t *testing.T) {
	f := newFixture(t)
	f.router.sandbox = func(context.Context, string) (string, error) { return "", errors.New("库连不上") }
	rel := asgA + "/" + taskA + "/out/x.txt"
	_, err := f.router.Read(t.Context(), rel)
	require.ErrorContains(t, err, "库连不上")
	assert.ErrorContains(t, f.router.Write(t.Context(), rel, []byte("y")), "库连不上")
}

// 建目录与独占新建同样只认任务目录：批次层与工作区根拒绝（ErrOutsideTask），暂存区拒绝
// （暂存件由附件包自己写）；任务目录里两者照常可用。
func TestMkdirAndCreate_RefuseOutsideTask(t *testing.T) {
	f := newFixture(t)
	for _, rel := range []string{"scratch.txt", asgA + "/inventory.txt"} {
		require.ErrorIs(t, f.router.Mkdir(t.Context(), rel), ErrOutsideTask)
		require.ErrorIs(t, f.router.Create(t.Context(), rel, []byte("x")), ErrOutsideTask)
	}
	stagingRel := StagingTop + "/pending/x.txt"
	require.ErrorIs(t, f.router.Mkdir(t.Context(), stagingRel), workspace.ErrStagingReadOnly)
	require.ErrorIs(t, f.router.Create(t.Context(), stagingRel, []byte("x")), workspace.ErrStagingReadOnly)

	require.NoError(t, f.router.Mkdir(t.Context(), asgA+"/"+taskA+"/out"))
	require.NoError(t, f.router.Create(t.Context(), asgA+"/"+taskA+"/out/new.txt", []byte("v")))
	fc, err := f.router.Read(t.Context(), asgA+"/"+taskA+"/out/new.txt")
	require.NoError(t, err)
	assert.Equal(t, "v", fc.Content)
}

// 暂存件可删：撤下的附件上传要能清掉。
func TestDelete_StagingFile(t *testing.T) {
	f := newFixture(t)
	require.NoError(t, f.staging.Write("pending/u1/gone.txt", []byte("x")))
	require.NoError(t, f.router.Delete(t.Context(), StagingTop+"/pending/u1/gone.txt"))
	_, err := f.staging.Stat("pending/u1/gone.txt")
	assert.Error(t, err, "暂存件应已删除")
}

// 任务目录里的文件删除落在它那台沙盒上。
func TestDelete_TaskFile(t *testing.T) {
	f := newFixture(t)
	rel := asgA + "/" + taskA + "/out/x.txt"
	require.NoError(t, f.router.Write(t.Context(), rel, []byte("x")))
	require.NoError(t, f.router.Delete(t.Context(), rel))
	_, err := f.router.Read(t.Context(), rel)
	assert.Error(t, err, "删除后应读不到")
}

// 批次目录删除在一台沙盒上失败：如实报出是哪台（其余台照删，不因单台失败整体回滚）。
func TestDelete_BatchDirFailureReported(t *testing.T) {
	f := newFixture(t)
	realA, err := f.dials.Files("a")
	require.NoError(t, err)
	require.NoError(t, realA.Write(t.Context(), asgA+"/shared.txt", []byte("keep")))
	p := &fakePool{names: []string{"a", "b"}, files: map[string]sandbox.Files{
		"a": realA,
		"b": errOnDelete{Files: realA, err: errors.New("删除失败")},
	}}
	r := New(p, f.router.sandbox, f.staging)

	err = r.Delete(t.Context(), asgA)
	require.Error(t, err)
	require.ErrorContains(t, err, "沙盒 b")
	_, statErr := realA.Stat(t.Context(), asgA+"/shared.txt")
	assert.ErrorIs(t, statErr, fs.ErrNotExist, "成功那台的文件应已删除")
}

// 池里登记了查不到的名字：删除原样报出配置问题。
func TestDelete_PoolErrorSurfaces(t *testing.T) {
	f := newFixture(t)
	p := &fakePool{names: []string{"ghost"}, files: map[string]sandbox.Files{}}
	r := New(p, f.router.sandbox, f.staging)
	err := r.Delete(t.Context(), asgA)
	assert.ErrorIs(t, err, sandbox.ErrNotInPool)
}

// 合包读到一台写坏的临时包：如实报错，不给调用方一个残缺的 zip。
func TestZipAcross_ReportsUnreadablePart(t *testing.T) {
	f := newFixture(t)
	realA, err := f.dials.Files("a")
	require.NoError(t, err)
	p := &fakePool{names: []string{"a"}, files: map[string]sandbox.Files{"a": garbageZipFiles{Files: realA}}}
	r := New(p, f.router.sandbox, f.staging)
	err = r.Zip(t.Context(), asgA, &bytes.Buffer{})
	assert.ErrorContains(t, err, "读取沙盒的包")
}

// 单台的打包失败（不是「没有这个目录」）：报出是哪台，不继续合包。
func TestZipAcross_ReportsZipFailure(t *testing.T) {
	f := newFixture(t)
	realA, err := f.dials.Files("a")
	require.NoError(t, err)
	p := &fakePool{names: []string{"a"}, files: map[string]sandbox.Files{
		"a": errOnZip{Files: realA, err: errors.New("打包失败")},
	}}
	r := New(p, f.router.sandbox, f.staging)
	err = r.Zip(t.Context(), asgA, &bytes.Buffer{})
	require.ErrorContains(t, err, "沙盒 a")

	// 合包问到一台不在池里的沙盒：原样报出配置问题。
	p2 := &fakePool{names: []string{"ghost"}, files: map[string]sandbox.Files{}}
	err = New(p2, f.router.sandbox, f.staging).Zip(t.Context(), asgA, &bytes.Buffer{})
	require.ErrorIs(t, err, sandbox.ErrNotInPool)
}

// zipNames 读回 buf 里的 zip 条目名（合包与单台的打包结果都用它核对）。
func zipNames(t *testing.T, buf *bytes.Buffer) map[string]bool {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	require.NoError(t, err, "应为合法 zip")
	names := map[string]bool{}
	for _, e := range zr.File {
		names[e.Name] = true
	}
	return names
}
