// Package workspace 在一个根目录上做安全的文件操作（建目录、读写、删除、列树、打包）。
//
// 根目录有两种：沙盒的任务工作区（<data_dir>/workspace，树按 <assignment>/<task> 两级分层，沙盒在任务
// 目录下分 out/state 子目录）与 api 的附件暂存目录（<data_dir>/staging）。任务文件由 api 经沙盒的文件
// 接口读写，api 自己不打开工作区。工作区内容来自不受信沙箱（可创建任意符号链接），所有文件操作经
// os.Root 执行：路径解析由目录句柄在内核侧钳制，任何跟随符号链接逃出根目录的访问都会失败——不依赖
// 可被 TOCTOU 绕过的字符串前缀比对。
package workspace

import (
	"archive/zip"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Store 是文件操作的入口。所有路径参数都是相对根目录的斜杠路径（工作区的顶层段
// 即批次目录；暂存目录的顶层段是 conv / pending）。
type Store struct {
	root string   // 根目录真实路径（展示与测试用）
	r    *os.Root // 全部文件操作的唯一入口
}

// NewStore 校验并定位根目录（不存在则创建）。
func NewStore(root string) (*Store, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("workspace root: %w", err)
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("mkdir workspace root %s: %w", abs, err)
	}
	// 根目录解析为真实路径：符号链接逃逸检测的前缀比对必须基于同一解析
	// 基准（macOS 的临时目录本体就是符号链接）。
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace root %s: %w", abs, err)
	}
	r, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, fmt.Errorf("open workspace root %s: %w", resolved, err)
	}
	return &Store{root: resolved, r: r}, nil
}

// Close 释放根目录句柄。
func (s *Store) Close() error { return s.r.Close() }

// Root 返回工作区根目录绝对路径。
func (s *Store) Root() string { return s.root }

// MaxReadBytes 是单次读取的内容上限（超出返回截断标记）。
const MaxReadBytes = 4 << 20 // 4 MiB

// StateDirName 是沙盒会话状态目录（chromium 登录态与 $HOME 工具落盘，
// 见 sandbox 包 exec 环境）。它是沙盒内部状态而非操作员工件：文件面
// （树/读写/下载/归档）整体排除，数据按留存策略保留在盘。
const StateDirName = "state"

// isStatePath 报告相对路径是否落在会话状态子树。工作区树是批次/任务两级
// 分层（<assignment>/<task>/…），state 与 work/out 同挂在任务目录下——
// 排除判定必须认第三段，按第二段判（<assignment>/state）永远落空，state
// 子树会整棵漏进文件面。
func isStatePath(rel string) bool {
	segs := strings.SplitN(rel, "/", 4)
	return len(segs) >= 3 && segs[2] == StateDirName
}

// IsStagingPath 报告相对路径是否落在顶层的点前缀目录。那里只有系统自己的中转层——命令执行的
// 暂存根（.exec/）、附件暂存区（.staging/）——不是任务工件：不出现在文件树上，操作员的文件接口
// 对它们只读（下载通道要取得到附件），新建、改写、建目录、删除只由系统自己经本包做（见 httpapi
// 的 workspaces 路由与 ErrStagingReadOnly）。
func IsStagingPath(rel string) bool {
	first := rel
	if i := strings.IndexAny(first, "/\\"); i >= 0 {
		first = first[:i]
	}
	return strings.HasPrefix(first, ".")
}

// ErrStagingReadOnly 表示操作员的文件接口要往顶层的点前缀目录里写或删。此前经接口一次调用就能
// 删掉 .exec：所有在途命令的暂存目录随之消失，正在跑的命令丢了文件、产物发布失败。
var ErrStagingReadOnly = errors.New("顶层以点开头的目录是系统自己的工作目录（命令执行的暂存、附件的暂存），只能下载，不能新建、改写或删除")

// Entry 是文件树的一个节点（Path 为相对工作区根的斜杠路径，目录带尾
// 斜杠便于前端区分；Depth 为缩进层级）。
type Entry struct {
	Path    string    `json:"path"`
	Depth   int       `json:"depth"`
	Size    int64     `json:"size"`
	IsDir   bool      `json:"is_dir"`
	ModTime time.Time `json:"mod_time"`
}

// Tree 返回整棵工作区文件树。排序：顶层任务目录按活动时间最新在前
// （新任务的工件一眼可见），组内目录在前、路径字典序。
func (s *Store) Tree() ([]Entry, error) {
	var out []Entry
	err := fs.WalkDir(s.r.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		// 会话状态子树不属于文件面：整枝跳过（数据保留在盘）
		if isStatePath(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// 顶层点前缀子树（命令暂存 .exec/、附件暂存 .staging/）同样不属文件面：整枝跳过
		if IsStagingPath(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := rel
		depth := strings.Count(name, "/")
		if d.IsDir() {
			name += "/"
		}
		out = append(out, Entry{Path: name, Depth: depth, Size: info.Size(), IsDir: d.IsDir(), ModTime: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, err
	}

	SortTree(out)
	return out, nil
}

// SortTree 按文件树的展示顺序排序：顶层目录按 mtime 降序成组（新任务的工件一眼可见），组内目录在前、
// 路径字典序，顶层散文件殿后。合并多处来的条目（沙盒池里各台的树）也按它排。
func SortTree(out []Entry) {
	topDirs := map[string]time.Time{}
	topRank := map[string]int{}
	rank := 0
	for _, e := range out {
		if e.Depth != 0 || !e.IsDir {
			continue
		}
		topDirs[topSegment(e.Path)] = e.ModTime
	}
	names := make([]string, 0, len(topDirs))
	for name := range topDirs {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if !topDirs[names[i]].Equal(topDirs[names[j]]) {
			return topDirs[names[i]].After(topDirs[names[j]])
		}
		return names[i] < names[j]
	})
	for _, n := range names {
		topRank[n] = rank
		rank++
	}
	fileRank := rank
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		ka, kb := treeGroupKey(a, topRank, fileRank), treeGroupKey(b, topRank, fileRank)
		if ka != kb {
			return ka < kb
		}
		return a.Path < b.Path
	})
}

// topSegment 报告条目属于哪个顶层段：目录之下的是那个目录的名字（不带尾斜杠），顶层散文件是它自己。
// 登记各段的修改时间与查找条目的归属都经它：两处各自推导的话，键的写法稍有出入（带不带尾斜杠）
// 就对不上，排序会悄悄退化成纯字典序。
func topSegment(path string) string {
	if i := strings.IndexByte(path, '/'); i >= 0 {
		return path[:i]
	}
	return path
}

func treeGroupKey(e Entry, topRank map[string]int, fileRank int) string {
	if r, ok := topRank[topSegment(e.Path)]; ok {
		return fmt.Sprintf("%04d|%s", r, e.Path)
	}
	return fmt.Sprintf("%04d|%s", fileRank, e.Path)
}

// FileContent 是读取结果：文本原样返回，二进制以 base64 编码并标记
// binary（前端据此禁用编辑器）。
type FileContent struct {
	Path      string    `json:"path"`
	Binary    bool      `json:"binary"`
	Content   string    `json:"content"`
	Size      int64     `json:"size"`
	Truncated bool      `json:"truncated"`
	ModTime   time.Time `json:"mod_time"`
}

// Read 读取工作区内的一个文件。
func (s *Store) Read(rel string) (FileContent, error) {
	clean, err := s.resolve(rel)
	if err != nil {
		return FileContent{}, err
	}
	f, info, err := s.openRegular(clean, rel)
	if err != nil {
		return FileContent{}, err
	}
	defer func() { _ = f.Close() }()

	// 读到结尾或上限为止：空文件读到的是空内容（单次 f.Read 对空文件返回 io.EOF，不是错误），
	// io.Reader 也允许单次调用返回少于请求的字节数。
	data, err := io.ReadAll(io.LimitReader(f, MaxReadBytes))
	if err != nil {
		return FileContent{}, fmt.Errorf("read %s: %w", rel, err)
	}
	content := string(data)
	binary := !utf8.Valid(data)
	if binary {
		content = base64.StdEncoding.EncodeToString(data)
	}
	return FileContent{
		Path:      filepath.ToSlash(rel),
		Binary:    binary,
		Content:   content,
		Size:      info.Size(),
		Truncated: info.Size() > int64(len(data)),
		ModTime:   info.ModTime(),
	}, nil
}

// OpenFile 打开工作区内的一个文件供流式读取（下载通道）。
func (s *Store) OpenFile(rel string) (*os.File, os.FileInfo, error) {
	clean, err := s.resolve(rel)
	if err != nil {
		return nil, nil, err
	}
	info, err := s.r.Stat(clean)
	if err != nil {
		return nil, nil, err
	}
	if info.IsDir() {
		return nil, nil, fmt.Errorf("%s 是目录（目录下载走 ZipTo）", rel)
	}
	return s.openRegular(clean, rel)
}

// openRegular 只读打开根内的一个普通文件。工作区内容来自沙盒，命令能在里面建命名管道、
// 设备文件：打开命名管道的读会一直等写方，读、下载、归档请求就此挂住。所以打开不阻塞
// （openNonBlock），打开后按句柄确认是普通文件，其余一律拒绝。
func (s *Store) openRegular(clean, rel string) (*os.File, os.FileInfo, error) {
	f, err := s.r.OpenFile(clean, os.O_RDONLY|openNonBlock, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		if info.IsDir() {
			return nil, nil, fmt.Errorf("%s 是目录", rel)
		}
		return nil, nil, fmt.Errorf("%s 不是普通文件", rel)
	}
	return f, info, nil
}

// checkDir 校验 clean 是根内已存在的目录——打包前置校验，保证尚未写出任何字节时
// 就能把「不存在 / 不是目录」报给调用方（否则 HTTP 层已发出 200 头）。
func (s *Store) checkDir(clean, rel string) error {
	info, err := s.r.Stat(clean)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s 不是目录", rel)
	}
	return nil
}

// ZipTo 把工作区内的一个目录打包写入 w（下载通道，流式不落临时文件）。
func (s *Store) ZipTo(rel string, w io.Writer) error {
	clean, err := s.resolve(rel)
	if err != nil {
		return err
	}
	if err := s.checkDir(clean, rel); err != nil {
		return err
	}
	base := path.Base(clean)
	zw := zip.NewWriter(w)
	fsys := s.r.FS()
	err = fs.WalkDir(fsys, clean, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		arc := "."
		if p != clean {
			arc = strings.TrimPrefix(p, clean+"/")
		}
		// 目录归档与文件树同一口径排除会话状态子树与顶层暂存区（数据保留在盘，不进交付包）：
		// 按工作区根的路径 p 判定——按下载目录的相对路径判，归档整个批次时看到的是
		// <任务>/state，各任务的浏览器登录态会被打进可分享的 ZIP。
		if p != clean && (isStatePath(p) || IsStagingPath(p)) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			_, err = zw.Create(path.Join(base, arc) + "/")
			return err
		}
		// 只归档普通文件：符号链接不展开（避免重复与环），命名管道、设备文件不是产物（打开
		// 命名管道会一直等写方，整个下载就此挂住）。
		if !d.Type().IsRegular() {
			return nil
		}
		dInfo, err := d.Info()
		if err != nil {
			return err
		}
		hdr := &zip.FileHeader{Name: path.Join(base, arc), Modified: dInfo.ModTime()}
		hdr.SetMode(dInfo.Mode())
		zwEntry, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, _, err := s.openRegular(p, p)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		_, err = io.Copy(zwEntry, f)
		return err
	})
	if err != nil {
		_ = zw.Close()
		return err
	}
	return zw.Close()
}

// Write 创建或覆盖工作区内的一个文件（父目录自动创建；空数据合法）。
func (s *Store) Write(rel string, data []byte) error {
	clean, err := s.resolve(rel)
	if err != nil {
		return err
	}
	if err := s.r.MkdirAll(path.Dir(clean), 0o750); err != nil {
		return err
	}
	// 工作区文件是共享工件（沙箱回连/交付下载），0640 组可读为刻意选择，非密钥。
	return s.r.WriteFile(clean, data, 0o640)
}

// Create 新建工作区内的一个文件（父目录自动创建；空数据合法）。与 Write 不同，它是独占创建：
// 同名文件或目录已存在即返回 ErrExists，原内容不动——「新建」若走覆盖写，重名就清空了已有文件。
// 名字的占用与创建是同一个原子操作（O_EXCL），并发同名新建只有一个成功。
func (s *Store) Create(rel string, data []byte) error {
	clean, err := s.resolve(rel)
	if err != nil {
		return err
	}
	if err := s.r.MkdirAll(path.Dir(clean), 0o750); err != nil {
		return err
	}
	f, err := s.r.OpenFile(clean, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if errors.Is(err, fs.ErrExist) {
		return ErrExists
	}
	if err != nil {
		// 打开失败但名字已存在：占名的语义与文件占用相同，都是「换一个名字」。Windows 上对
		// 已存在目录做 O_EXCL 打开报的是 is a directory 而不是 ErrExist——错误文本里的平台
		// 细节对调用方没有可操作性，按目标是否存在统一定性。
		if _, serr := s.r.Stat(clean); serr == nil {
			return ErrExists
		}
		return err
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		_ = s.r.Remove(clean) // 写到一半失败不留半成品：名字是本次新建占的
		return writeErr
	}
	return nil
}

// ErrTooLarge 报告写入内容超出大小上限（半成品文件已清理）。
var ErrTooLarge = errors.New("内容超过大小上限")

// ErrExists 报告目标路径已存在（调用方决定改名重试还是报错）。
var ErrExists = errors.New("目标已存在")

// WriteFrom 流式写入一个文件（父目录自动创建），写入量超过 limit 即中止、
// 清理半成品并返回 ErrTooLarge。附件上传通道用：http 层已把 multipart 解析成
// 临时文件，此处直接拷贝落盘，不经全量内存缓冲。
func (s *Store) WriteFrom(rel string, r io.Reader, limit int64) (int64, error) {
	clean, err := s.resolve(rel)
	if err != nil {
		return 0, err
	}
	if err := s.r.MkdirAll(path.Dir(clean), 0o750); err != nil {
		return 0, err
	}
	// O_EXCL：目标已存在即返回 ErrExists，由调用方改名重试——并发同名上传
	// 不会互相截断覆盖（名字的占用与创建是同一个原子操作）。
	f, err := s.r.OpenFile(clean, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if errors.Is(err, fs.ErrExist) {
		return 0, ErrExists
	}
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(f, io.LimitReader(r, limit+1))
	closeErr := f.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr == nil && n > limit {
		_ = s.r.Remove(clean)
		return n, ErrTooLarge
	}
	if copyErr != nil {
		_ = s.r.Remove(clean)
	}
	return n, copyErr
}

// RemoveIfEmptyDir 删除一个空目录（非空/不存在均为 no-op）——暂存中转层的
// 失败清理用：目录里可能有并发上传的他人文件，只在真空时移除，绝不递归。
func (s *Store) RemoveIfEmptyDir(rel string) error {
	clean, err := s.resolve(rel)
	if err != nil {
		return err
	}
	_ = s.r.Remove(clean) // 非空 / 不存在都会失败，按约定视为 no-op
	return nil
}

// Stat 返回工作区内路径的文件信息（不存在返回 fs.ErrNotExist）。
func (s *Store) Stat(rel string) (fs.FileInfo, error) {
	clean, err := s.resolve(rel)
	if err != nil {
		return nil, err
	}
	return s.r.Stat(clean)
}

// ReadDir 列出工作区内一个目录的直接子项（含隐藏子树——附件暂存清扫是
// 唯一需要枚举 .staging 的通道；目录不存在返回 fs.ErrNotExist）。
func (s *Store) ReadDir(rel string) ([]fs.FileInfo, error) {
	clean, err := s.resolve(rel)
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(s.r.FS(), clean)
	if err != nil {
		return nil, err
	}
	out := make([]fs.FileInfo, 0, len(entries))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue // 并发删除的竞态子项跳过
		}
		out = append(out, info)
	}
	return out, nil
}

// MoveFile 把工作区内一个文件改移到新相对路径（同根内，不跨文件系统）。
// 目标已存在返回 ErrExists（不覆盖）——重名消解由调用方决定（附件落位要
// 保住双方：inbox 里可能是早前上传的同名件，不能静默顶掉）。
// 先建硬链接再删源：建链接在目标已存在时原子失败，占名与落位是同一个操作。先查目标再改名
// 不行——查过之后并发上传建出的同名文件会被改名顶掉，两边都报成功。
func (s *Store) MoveFile(oldRel, newRel string) error {
	src, err := s.resolve(oldRel)
	if err != nil {
		return err
	}
	dst, err := s.resolve(newRel)
	if err != nil {
		return err
	}
	if err := s.r.MkdirAll(path.Dir(dst), 0o750); err != nil {
		return err
	}
	if err := s.r.Link(src, dst); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return ErrExists
		}
		return err
	}
	if err := s.r.Remove(src); err != nil {
		_ = s.r.Remove(dst) // 源删不掉就撤回落位：不留下两处同一份文件
		return err
	}
	return nil
}

// Mkdir 创建工作区内的一级目录（父目录自动创建）。
func (s *Store) Mkdir(rel string) error {
	clean, err := s.resolve(rel)
	if err != nil {
		return err
	}
	return s.r.MkdirAll(clean, 0o750)
}

// Delete 删除工作区内的文件或目录（目录递归；根目录受保护）。
func (s *Store) Delete(rel string) error {
	clean := path.Clean("/" + strings.ReplaceAll(rel, "\\", "/"))
	clean = strings.TrimPrefix(clean, "/")
	if clean == "" || clean == "." {
		return fmt.Errorf("拒绝删除工作区根目录")
	}
	clean, err := s.resolve(rel)
	if err != nil {
		return err
	}
	return s.r.RemoveAll(clean)
}

// resolve 对相对路径做词法校验并规范化为根内斜杠路径：穿越序列、绝对路径、
// 非法段与会话状态子树一律拒绝。符号链接逃逸不在此判断——由 os.Root 在每次
// 实际访问时于内核侧拒绝（词法校验 + 句柄钳制，两层互不依赖）。
func (s *Store) resolve(rel string) (string, error) {
	// 绝对路径与穿越序列看原始形式即拒绝——规范化吞掉前导斜杠/抵消的
	// ".." 是猜测性放行，显式意图不值得猜。
	if strings.HasPrefix(rel, "/") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("拒绝绝对路径: %q", rel)
	}
	for _, seg := range strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return "", fmt.Errorf("路径穿越序列: %q", rel)
		}
	}
	clean := path.Clean("/" + strings.ReplaceAll(rel, "\\", "/"))
	clean = strings.TrimPrefix(clean, "/")
	if clean == "" || clean == "." {
		return "", fmt.Errorf("文件路径必填")
	}
	for _, seg := range strings.Split(clean, "/") {
		if !isSafeSegment(seg) {
			return "", fmt.Errorf("非法路径段: %q", seg)
		}
	}
	if isStatePath(clean) {
		return "", fmt.Errorf("%s 为沙盒会话状态，不在文件面", StateDirName)
	}
	return clean, nil
}

// isSafeSegment 对单段路径做黑名单校验：拒绝空段、相对引用（./..）与控制
// 字符；其余 unicode 字符（中文笔记、带空格的名字等）全部合法——工作区是
// 用户与 agent 的自由文件面，字符白名单会误伤真实文件名。
func isSafeSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	for _, r := range seg {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
