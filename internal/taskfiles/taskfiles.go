// Package taskfiles 是 api 的任务文件面：任务的文件在它所属沙盒的盘上（经沙盒的文件接口读写），
// 任务建立之前上传的附件暂存在 api 本机。沙盒成池之后 api 不再直接碰任何一台沙盒的盘。
//
// 路径仍是一棵树：<批次>/<任务>/…，以及附件暂存区 .staging/…。按路径路由：
//   - .staging/… → api 本机的暂存目录；
//   - <批次>/<任务>/… → 那个任务所属的沙盒；
//   - 批次目录本身 → 它下面的任务可能分在几台沙盒上：读（打包下载）与删除对每台都做；
//   - 文件只能建在任务目录里——批次层与工作区根不属于任何一台沙盒。
//
// 整棵树是各台沙盒的树合并：同一批次目录在几台上都有时并成一项。
package taskfiles

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/google/uuid"

	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/workspace"
)

var log = logx.New("taskfiles")

// StagingTop 是附件暂存区在文件树里的顶层名（路径以它开头的在 api 本机）。
const StagingTop = ".staging"

// TaskSandbox 查任务所属的沙盒名（*task.Store 经适配满足）；任务不存在返回包裹 fs.ErrNotExist 的错误。
type TaskSandbox func(ctx context.Context, taskID string) (string, error)

// Pool 是沙盒池（*sandbox.Pool 满足）。
type Pool interface {
	Names() []string
	Files(name string) (sandbox.Files, error)
}

// ErrOutsideTask 表示要在任务目录之外新建或改写：批次层、工作区根，与已不在库里的任务都算——它们
// 的文件可能在哪一台沙盒上都有，写入没有确定的落点（读可以逐台找，写不行）。
var ErrOutsideTask = errors.New("文件只能放在任务目录（<批次>/<任务>/…）里：批次层、工作区根与已删除的任务都不能写入")

// Router 是 api 的任务文件面。
type Router struct {
	pool    Pool
	sandbox TaskSandbox
	staging *workspace.Store
}

// New 构造任务文件面：staging 是 api 本机的附件暂存目录（树里显示为 .staging/）。
func New(pool Pool, sandboxOf TaskSandbox, staging *workspace.Store) *Router {
	return &Router{pool: pool, sandbox: sandboxOf, staging: staging}
}

// Staging 返回 api 本机的暂存目录（附件包用）。
func (r *Router) Staging() *workspace.Store { return r.staging }

// StagingRel 把树里的暂存路径（.staging/…）换成暂存目录里的相对路径；不是暂存路径 ok 为 false。
//
// 认出来的结果一定是不带前导斜杠的相对路径：调用方拿它拼暂存目录，斜杠开头的值会被当成绝对
// 路径。暂存顶层后面多出来的斜杠只是重复的分隔符（.staging//x 就是 .staging/x），一并去掉；
// 「..」段原样留着，由暂存目录自己拒绝——抵消穿越序列是猜测性放行，不该在这一层做。
func StagingRel(rel string) (string, bool) {
	clean := strings.TrimPrefix(strings.ReplaceAll(rel, "\\", "/"), "/")
	if clean == StagingTop || clean == StagingTop+"/" {
		return "", true
	}
	if after, ok := strings.CutPrefix(clean, StagingTop+"/"); ok {
		return strings.TrimLeft(after, "/"), true
	}
	return "", false
}

// place 是一条路径的归属：暂存区、某台沙盒（任务目录里），或批次层（可能分在几台沙盒上）。
type place struct {
	stagingRel string        // 暂存路径在暂存目录里的相对路径（isStaging 时）
	isStaging  bool          // 在 api 本机的暂存区
	files      sandbox.Files // 任务目录里：所属沙盒
	batch      bool          // 批次目录本身或工作区根下的散项（不在任何任务目录里）
}

// locate 判定一条路径归谁。任务目录按路径第二段的任务 ID 查所属沙盒；第二段不是任务 ID、或任务
// 已经不在了（删掉的任务在工作区里可能还留着目录），都按批次层处理——那里不专属任何一台沙盒。
func (r *Router) locate(ctx context.Context, rel string) (place, error) {
	if srel, ok := StagingRel(rel); ok {
		return place{stagingRel: srel, isStaging: true}, nil
	}
	segs := strings.Split(strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/"), "/")
	if len(segs) < 2 || segs[0] == "" {
		return place{batch: true}, nil
	}
	if _, err := uuid.Parse(segs[1]); err != nil {
		// 不是 UUID：批次层下的普通目录，按批次层处理（解析失败在这里正是判据）
		return place{batch: true}, nil //nolint:nilerr // 见上
	}
	name, ownTask, err := r.sandboxOf(ctx, segs[1])
	switch {
	case err != nil:
		return place{}, err
	case !ownTask:
		// 任务已不在库里：它留下的目录不专属任何一台沙盒
		return place{batch: true}, nil
	}
	files, err := r.pool.Files(name)
	if err != nil {
		return place{}, err
	}
	return place{files: files}, nil
}

// sandboxOf 查任务所属的沙盒名。任务不在库里（工作区里可能还留着它的目录）ownTask 为 false——那不是
// 错误；查库本身失败才是。
func (r *Router) sandboxOf(ctx context.Context, taskID string) (name string, ownTask bool, err error) {
	name, err = r.sandbox(ctx, taskID)
	switch {
	case err == nil:
		return name, true, nil
	case errors.Is(err, fs.ErrNotExist):
		return "", false, nil
	default:
		return "", false, err
	}
}

// Tree 返回整棵文件树：各台沙盒的树合并（同一目录在几台上都有时并成一项，取最新的修改时间）。
// 连不上的沙盒跳过，它们的名字在 unreachable 里——树照常给出，调用方据此提示缺了哪几台。
func (r *Router) Tree(ctx context.Context) (entries []workspace.Entry, unreachable []string, err error) {
	merged := map[string]workspace.Entry{}
	for _, name := range r.pool.Names() {
		files, err := r.pool.Files(name)
		if err != nil {
			return nil, nil, err
		}
		got, err := files.Tree(ctx)
		if err != nil {
			log.Warn().Err(err).Str("sandbox", name).Msg("读取沙盒的文件树失败，树里暂缺这台的文件")
			unreachable = append(unreachable, name)
			continue
		}
		for _, e := range got {
			if prev, ok := merged[e.Path]; ok && prev.ModTime.After(e.ModTime) {
				continue
			}
			merged[e.Path] = e
		}
	}
	entries = make([]workspace.Entry, 0, len(merged))
	for _, e := range merged {
		entries = append(entries, e)
	}
	workspace.SortTree(entries)
	return entries, unreachable, nil
}

// Read 读文件。
func (r *Router) Read(ctx context.Context, rel string) (workspace.FileContent, error) {
	p, err := r.locate(ctx, rel)
	switch {
	case err != nil:
		return workspace.FileContent{}, err
	case p.isStaging:
		fc, err := r.staging.Read(p.stagingRel)
		fc.Path = rel
		return fc, err
	case p.batch:
		return r.readAnywhere(ctx, rel)
	}
	return p.files.Read(ctx, rel)
}

// readAnywhere 读工作区根下的散文件：在哪台上就读哪台。
func (r *Router) readAnywhere(ctx context.Context, rel string) (workspace.FileContent, error) {
	for _, name := range r.pool.Names() {
		files, err := r.pool.Files(name)
		if err != nil {
			return workspace.FileContent{}, err
		}
		fc, err := files.Read(ctx, rel)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		return fc, err
	}
	return workspace.FileContent{}, fmt.Errorf("%w: %s", fs.ErrNotExist, rel)
}

// Open 打开文件的字节流（下载通道），返回流与字节数。
func (r *Router) Open(ctx context.Context, rel string) (io.ReadCloser, int64, error) {
	p, err := r.locate(ctx, rel)
	switch {
	case err != nil:
		return nil, 0, err
	case p.isStaging:
		f, info, err := r.staging.OpenFile(p.stagingRel)
		if err != nil {
			return nil, 0, err
		}
		return f, info.Size(), nil
	case p.batch:
		for _, name := range r.pool.Names() {
			files, err := r.pool.Files(name)
			if err != nil {
				return nil, 0, err
			}
			rc, n, err := files.Open(ctx, rel)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return rc, n, err
		}
		return nil, 0, fmt.Errorf("%w: %s", fs.ErrNotExist, rel)
	}
	return p.files.Open(ctx, rel)
}

// Zip 把目录打包写进 w。批次目录的任务可能分在几台沙盒上：各台的包合成一个（每台先落到临时
// 文件——读 zip 要能随机访问）。开始写出之后的失败只能截断。
func (r *Router) Zip(ctx context.Context, rel string, w io.Writer) error {
	p, err := r.locate(ctx, rel)
	switch {
	case err != nil:
		return err
	case p.isStaging:
		return r.staging.ZipTo(p.stagingRel, w)
	case !p.batch:
		return p.files.Zip(ctx, rel, w)
	}
	return r.zipAcross(ctx, rel, w)
}

func (r *Router) zipAcross(ctx context.Context, rel string, w io.Writer) error {
	var parts []*os.File
	defer func() {
		for _, f := range parts {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	for _, name := range r.pool.Names() {
		files, err := r.pool.Files(name)
		if err != nil {
			return err
		}
		f, err := os.CreateTemp("", "liusha-zip-*")
		if err != nil {
			return fmt.Errorf("打包临时文件: %w", err)
		}
		parts = append(parts, f)
		if err := files.Zip(ctx, rel, f); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				parts = parts[:len(parts)-1]
				_ = f.Close()
				_ = os.Remove(f.Name())
				continue
			}
			return fmt.Errorf("沙盒 %s: %w", name, err)
		}
	}
	if len(parts) == 0 {
		return fmt.Errorf("%w: %s", fs.ErrNotExist, rel)
	}
	zw := zip.NewWriter(w)
	seen := map[string]bool{}
	for _, f := range parts {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		zr, err := zip.NewReader(f, info.Size())
		if err != nil {
			return fmt.Errorf("读取沙盒的包: %w", err)
		}
		for _, e := range zr.File {
			if seen[e.Name] { // 批次目录本身在每台的包里都有一项
				continue
			}
			seen[e.Name] = true
			if err := zw.Copy(e); err != nil {
				return err
			}
		}
	}
	return zw.Close()
}

// Write 创建或覆盖任务目录里的文件。
func (r *Router) Write(ctx context.Context, rel string, data []byte) error {
	files, err := r.taskFiles(ctx, rel)
	if err != nil {
		return err
	}
	return files.Write(ctx, rel, data)
}

// Create 在任务目录里独占新建文件（同名已存在返回包裹 workspace.ErrExists 的错误）。
func (r *Router) Create(ctx context.Context, rel string, data []byte) error {
	files, err := r.taskFiles(ctx, rel)
	if err != nil {
		return err
	}
	_, err = files.Create(ctx, rel, bytes.NewReader(data), int64(len(data))+1)
	return err
}

// Mkdir 在任务目录里建目录。
func (r *Router) Mkdir(ctx context.Context, rel string) error {
	files, err := r.taskFiles(ctx, rel)
	if err != nil {
		return err
	}
	return files.Mkdir(ctx, rel)
}

// Delete 删文件或目录。批次目录在每台沙盒上都删（任务可能分在几台上）。
func (r *Router) Delete(ctx context.Context, rel string) error {
	p, err := r.locate(ctx, rel)
	switch {
	case err != nil:
		return err
	case p.isStaging:
		return r.staging.Delete(p.stagingRel)
	case !p.batch:
		return p.files.Delete(ctx, rel)
	}
	var errs []error
	for _, name := range r.pool.Names() {
		files, err := r.pool.Files(name)
		if err != nil {
			return err
		}
		if err := files.Delete(ctx, rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("沙盒 %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// taskFiles 返回写操作的落点：只有任务目录里的路径可写（暂存区由附件包自己写）。
func (r *Router) taskFiles(ctx context.Context, rel string) (sandbox.Files, error) {
	p, err := r.locate(ctx, rel)
	switch {
	case err != nil:
		return nil, err
	case p.isStaging:
		return nil, workspace.ErrStagingReadOnly
	case p.batch:
		return nil, ErrOutsideTask
	}
	return p.files, nil
}
