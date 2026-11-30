package server

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/sandbox"
)

// execOutput 是一次执行专属的产物暂存目录：本次命令的 $OUTPUT_DIR 指向它，而不是任务
// 共享的 out/。同任务的执行可以并发（executor 并行动作），共享目录上的前后快照差分
// 区分不了「并发执行期间别人写的文件」，会把别人的产物报成自己的；暂存目录里新落的
// 文件则只可能来自本次命令。
//
// 契约兼容：暂存目录预置 out/ 既有文件的硬链接，`cat "$OUTPUT_DIR/旧产物"` 照常可读，
// `>>` 原地追加经链接写回 out/ 的同一文件。命令结束后 publish 把新文件移入 out/。用硬链接而
// 不是符号链接：Windows 上建符号链接需要管理员权限或开发者模式，硬链接各平台都无需特权
// （暂存目录与 out/ 同在工作区根下，必在同一卷上）。
type execOutput struct {
	dir    string               // 本次执行的 $OUTPUT_DIR
	shared string               // 任务共享产物目录 out/
	before map[string]time.Time // 执行前 out/ 顶层文件 → mtime（原地改写的归属判断）
	links  map[string]fileID    // 预置链接自身的身份：发布时据此认出「仍是预置的那个文件」
}

// stageOutput 在工作区根 root 下的顶层点目录 .exec/ 建本次执行的暂存产物目录：与 out/ 同一
// 文件系统（移入是原子改名），顶层点目录不进工作区文件面、不受留存清扫。
func stageOutput(root, shared string) (*execOutput, error) {
	parent := filepath.Join(root, ".exec")
	if err := os.MkdirAll(parent, 0o750); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", parent, err)
	}
	dir, err := os.MkdirTemp(parent, "out-")
	if err != nil {
		return nil, fmt.Errorf("建执行产物暂存目录: %w", err)
	}
	o := &execOutput{dir: dir, shared: shared, before: snapshotDir(shared), links: map[string]fileID{}}
	for name := range o.before {
		link := filepath.Join(dir, name)
		if err := os.Link(filepath.Join(shared, name), link); err != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("预置既有产物链接 %s: %w", name, err)
		}
		id, err := identify(link)
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("预置既有产物链接 %s: %w", name, err)
		}
		o.links[name] = id
	}
	return o, nil
}

// publish 把本次执行的产物移入 out/ 并返回其附件（b64）。归属本次的只有两类：暂存
// 目录里新落的文件，以及经预置链接原地改写过的既有产物。附件上限：总大小
// maxTotalSize、数量 maxFileCount，超限的文件照常落 out/、只给 warning；子目录整体
// 移入 out/，不作附件（不递归，避免 chrome cache 等噪音）。
func (o *execOutput) publish() ([]sandbox.Attachment, []string) {
	defer func() { _ = os.RemoveAll(o.dir) }()
	entries, err := os.ReadDir(o.dir)
	if err != nil {
		return nil, []string{fmt.Sprintf("scan output dir: %v", err)}
	}
	var (
		files    []sandbox.Attachment
		warnings []string
		total    int64
	)
	attach := func(name, path string) {
		if len(files) >= maxFileCount {
			warnings = append(warnings, fmt.Sprintf("file '%s' skipped (count limit %d reached)", name, maxFileCount))
			return
		}
		data, err := readProduct(path, maxTotalSize-total)
		if errors.Is(err, errTooLarge) {
			warnings = append(warnings, fmt.Sprintf("file '%s' skipped (would exceed total limit %dKB)", name, maxTotalSize/1024))
			return
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("read '%s': %v", name, err))
			return
		}
		files = append(files, sandbox.Attachment{Name: name, B64: base64.StdEncoding.EncodeToString(data)})
		total += int64(len(data))
	}

	for _, e := range entries {
		name := e.Name()
		staged := filepath.Join(o.dir, name)
		if isCaptureFile(name) {
			// 输出留档由收集器直接写进 out/（见 exec_capture.go），不是本次执行的产物：它可能已在
			// out/ 顶层、被本执行的暂存目录预置进来（甚至别次执行仍在写入），收编会把可能巨大
			// 的文件 base64 进响应。模型经 cwd 或绝对路径照常能读它。
			continue
		}
		if strings.HasPrefix(name, ".") {
			if _, linked := o.links[name]; !linked {
				// cwd 里的点条目是工具的 scratch（如 .msf4 缓存），不是产物：随暂存目录删除，
				// 不进 out。out 里本就有的点文件会被预置链接（links 里有名字），照常走下面的流程。
				continue
			}
		}
		if !e.IsDir() && !e.Type().IsRegular() {
			// 命名管道、符号链接、设备文件不是产物：打开命名管道会阻塞在没有写方的读上，符号链接
			// 会把产物目录之外的文件带出去。随暂存目录删除，不进 out/（工作区读它们同样会卡住）。
			warnings = append(warnings, fmt.Sprintf("'%s' skipped (not a regular file)", name))
			continue
		}
		target := filepath.Join(o.shared, name)
		if info, ok := o.prelinked(name, staged); ok {
			// 预置链接：只有经它原地改写过的既有产物归属本次。改写经硬链接已落到 out/ 的同一
			// 文件；但若 out/ 里的同名文件期间已被并发执行替换，本次改写的是被替换掉的旧版——
			// 作为本次附件返回，不覆盖别人的新版。
			if info.ModTime().Equal(o.before[name]) {
				continue
			}
			if cur, err := identify(target); err == nil && cur == o.links[name] {
				attach(name, target)
			} else {
				attach(name, staged)
				warnings = append(warnings, fmt.Sprintf("'%s' was replaced in out/ by a concurrent execution; this change is returned as an attachment only", name))
			}
			continue
		}
		if e.IsDir() {
			if err := moveInto(staged, target); err != nil {
				warnings = append(warnings, fmt.Sprintf("move subdirectory '%s': %v", name, err))
			} else {
				warnings = append(warnings, fmt.Sprintf("subdirectory '%s' skipped (not recursive)", name))
			}
			continue
		}
		// 先读暂存件再移入：并发执行写出同名文件时，各自附件是各自的内容。
		attach(name, staged)
		if err := os.Rename(staged, target); err != nil {
			warnings = append(warnings, fmt.Sprintf("move '%s' into out/: %v", name, err))
		}
	}
	return files, warnings
}

// errTooLarge 表示产物超出剩余的附件额度。
var errTooLarge = errors.New("超出附件额度")

// readProduct 读一个产物文件，至多 limit 字节：只认普通文件（不跟随符号链接、打开不阻塞），
// 读到的超过 limit 返回 errTooLarge。大小以实际读到的为准——命令留下的后台进程可能还在往里写，
// 先看大小再整读挡不住它继续变大。
func readProduct(path string, limit int64) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if before.Size() > limit {
		return nil, errTooLarge
	}
	f, err := os.OpenFile(path, os.O_RDONLY|openNonBlock, 0) // #nosec G304 // 路径限于本任务产物目录
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return nil, errors.New("file changed while being read")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errTooLarge
	}
	return data, nil
}

// prelinked 判断暂存目录里的 name 是否仍是 stageOutput 预置的那个文件（与预置时记下的身份
// 相同），是则返回它此刻的状态。比对的是预置时的身份而不是此刻 out/ 里的文件：out/ 里的同名
// 文件可能已被并发执行替换。命令以替换方式改写它（写新文件再改名）后就不再是，按新产物处理。
func (o *execOutput) prelinked(name, staged string) (os.FileInfo, bool) {
	link, ok := o.links[name]
	if !ok {
		return nil, false
	}
	if id, err := identify(staged); err != nil || id != link {
		return nil, false
	}
	info, err := os.Stat(staged)
	if err != nil {
		return nil, false
	}
	return info, true
}

// discard 放弃本次执行的暂存目录（命令未能运行时）。
func (o *execOutput) discard() { _ = os.RemoveAll(o.dir) }

// moveInto 把暂存目录下的子目录并入 out/：目标不存在时整体改名，已存在时逐项合并。
func moveInto(src, dst string) error {
	if _, err := os.Lstat(dst); os.IsNotExist(err) {
		return os.Rename(src, dst)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o750); err != nil {
		return err
	}
	for _, e := range entries {
		s, d := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := moveInto(s, d); err != nil {
				return err
			}
			continue
		}
		if err := os.Rename(s, d); err != nil {
			return err
		}
	}
	return nil
}
