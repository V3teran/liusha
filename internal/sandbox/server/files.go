package server

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"sync"

	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/workspace"
)

// 任务文件接口：任务的文件在它所属沙盒的盘上，api 的文件面（目录树、读写、下载、附件落位）经
// 这里读写，不直接碰盘——沙盒成池之后每台各有自己的盘。全部操作经 workspace.Store（os.Root 在
// 内核侧钳制路径，工作区里的符号链接逃不出根）。顶层以点开头的目录是沙盒自己的中转层（命令执行
// 的暂存），这里只读。
//
//	GET    /files/tree            整棵树
//	GET    /files/content?path=   读文件（文本原样，二进制 base64）
//	GET    /files/stat?path=      文件信息
//	GET    /files/raw?path=       原样字节流
//	GET    /files/zip?path=       目录打包（zip 流）
//	PUT    /files/content?path=   创建或覆盖
//	POST   /files/content?path=   独占新建（同名已存在 409），请求体流式写入，至多 limit 字节（413）
//	POST   /files/dir?path=       建目录
//	DELETE /files?path=           删文件或目录
//
// 错误码与 workspace 的错误一一对应：不存在 404、已存在 409、超过上限 413，其余 400——客户端据此
// 还原成同样的错误（sandbox.HTTPClient 的文件方法）。

// maxWriteBytes 是覆盖写的请求体上限：文件面的编辑入口（大文件走流式新建）。
const maxWriteBytes = 16 << 20

func (s *Server) routeFiles() {
	h := func(f http.HandlerFunc) http.Handler { return s.requireToken(f) }
	s.mux.Handle("GET /files/tree", h(s.handleFileTree))
	s.mux.Handle("GET /files/content", h(s.handleFileRead))
	s.mux.Handle("GET /files/stat", h(s.handleFileStat))
	s.mux.Handle("GET /files/raw", h(s.handleFileRaw))
	s.mux.Handle("GET /files/zip", h(s.handleFileZip))
	s.mux.Handle("PUT /files/content", h(s.handleFileWrite))
	s.mux.Handle("POST /files/content", h(s.handleFileCreate))
	s.mux.Handle("POST /files/dir", h(s.handleFileMkdir))
	s.mux.Handle("DELETE /files", h(s.handleFileDelete))
}

// fileStore 是工作区的文件操作入口（首次使用时打开）。
type fileStore struct {
	once sync.Once
	ws   *workspace.Store
	err  error
}

func (s *Server) workspace(w http.ResponseWriter) (*workspace.Store, bool) {
	s.files.once.Do(func() { s.files.ws, s.files.err = workspace.NewStore(s.cfg.WorkspaceDir) })
	if s.files.err != nil {
		writeError(w, http.StatusInternalServerError, "打开工作区: %v", s.files.err)
		return nil, false
	}
	return s.files.ws, true
}

// fileError 按错误种类写响应（见文件开头的对应关系）。
func fileError(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	switch {
	case errors.Is(err, fs.ErrNotExist):
		code = http.StatusNotFound
	case errors.Is(err, workspace.ErrExists):
		code = http.StatusConflict
	case errors.Is(err, workspace.ErrTooLarge):
		code = http.StatusRequestEntityTooLarge
	}
	writeError(w, code, "%v", err)
}

// refuseInternal 拦下对沙盒中转层（顶层以点开头的目录）的写与删。
func refuseInternal(w http.ResponseWriter, rel string) bool {
	if !workspace.IsStagingPath(rel) {
		return false
	}
	writeError(w, http.StatusBadRequest, "%v", workspace.ErrStagingReadOnly)
	return true
}

func (s *Server) handleFileTree(w http.ResponseWriter, _ *http.Request) {
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	entries, err := ws.Tree()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

func (s *Server) handleFileRead(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	fc, err := ws.Read(r.URL.Query().Get("path"))
	if err != nil {
		fileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, fc)
}

func (s *Server) handleFileStat(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	info, err := ws.Stat(r.URL.Query().Get("path"))
	if err != nil {
		fileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sandbox.FileInfo{Size: info.Size(), IsDir: info.IsDir(), ModTime: info.ModTime()})
}

func (s *Server) handleFileRaw(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	f, info, err := ws.OpenFile(r.URL.Query().Get("path"))
	if err != nil {
		fileError(w, err)
		return
	}
	defer func() { _ = f.Close() }()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

func (s *Server) handleFileZip(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	rel := r.URL.Query().Get("path")
	// 先确认是目录：开始输出之后就回不了错误码了
	info, err := ws.Stat(rel)
	if err != nil {
		fileError(w, err)
		return
	}
	if !info.IsDir() {
		writeError(w, http.StatusBadRequest, "只能打包目录")
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.WriteHeader(http.StatusOK)
	if err := ws.ZipTo(rel, w); err != nil {
		filesLog.Warn().Err(err).Str("path", rel).Msg("目录打包中途失败，下载已截断")
	}
}

func (s *Server) handleFileWrite(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	if refuseInternal(w, rel) {
		return
	}
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxWriteBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "读取请求体: %v", err)
		return
	}
	if len(data) > maxWriteBytes {
		fileError(w, fmt.Errorf("%w（%d 字节）", workspace.ErrTooLarge, maxWriteBytes))
		return
	}
	if err := ws.Write(rel, data); err != nil {
		fileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sandbox.FileWritten{Size: int64(len(data))})
}

func (s *Server) handleFileCreate(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rel := q.Get("path")
	if refuseInternal(w, rel) {
		return
	}
	limit, err := strconv.ParseInt(q.Get("limit"), 10, 64)
	if err != nil || limit <= 0 {
		writeError(w, http.StatusBadRequest, "limit 须为正整数")
		return
	}
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	n, err := ws.WriteFrom(rel, r.Body, limit)
	if err != nil {
		fileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sandbox.FileWritten{Size: n})
}

func (s *Server) handleFileMkdir(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	if refuseInternal(w, rel) {
		return
	}
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	if err := ws.Mkdir(rel); err != nil {
		fileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sandbox.FileWritten{})
}

func (s *Server) handleFileDelete(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	if refuseInternal(w, rel) {
		return
	}
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	if err := ws.Delete(rel); err != nil {
		fileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sandbox.FileWritten{})
}
