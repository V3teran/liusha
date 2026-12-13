package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/workspace"
)

// FileInfo 是 /files/stat 的响应。
type FileInfo struct {
	Size    int64     `json:"size"`
	IsDir   bool      `json:"is_dir"`
	ModTime time.Time `json:"mod_time"`
}

// FileWritten 是写类文件接口的响应：写入的字节数（建目录、删除为 0）。
type FileWritten struct {
	Size int64 `json:"size"`
}

// Files 是一台沙盒的任务文件接口（见 server 的 files.go）：路径是相对工作区根的斜杠路径，错误与
// workspace 包同一套哨兵——不存在包裹 fs.ErrNotExist、已存在包裹 workspace.ErrExists、超过上限
// 包裹 workspace.ErrTooLarge。
type Files interface {
	Tree(ctx context.Context) ([]workspace.Entry, error)
	Read(ctx context.Context, rel string) (workspace.FileContent, error)
	Stat(ctx context.Context, rel string) (FileInfo, error)
	// Open 打开文件的字节流（返回流与字节数），调用方负责关闭。
	Open(ctx context.Context, rel string) (io.ReadCloser, int64, error)
	// Zip 把目录打包写进 w；开始写出之后的失败只能截断。
	Zip(ctx context.Context, rel string, w io.Writer) error
	// Write 创建或覆盖文件。
	Write(ctx context.Context, rel string, data []byte) error
	// Create 独占新建文件，r 流式写入，至多 limit 字节。
	Create(ctx context.Context, rel string, r io.Reader, limit int64) (int64, error)
	Mkdir(ctx context.Context, rel string) error
	Delete(ctx context.Context, rel string) error
}

// fileTimeout 是元数据类文件请求的上限；流式的（下载、打包、新建）跟随调用方的 ctx。
const fileTimeout = 30 * time.Second

func filePath(op, rel string, extra ...string) string {
	q := url.Values{"path": {rel}}
	for i := 0; i+1 < len(extra); i += 2 {
		q.Set(extra[i], extra[i+1])
	}
	return "/files/" + op + "?" + q.Encode()
}

// Tree 实现 Files。
func (c *HTTPClient) Tree(ctx context.Context) ([]workspace.Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()
	var out []workspace.Entry
	if err := c.fileJSON(ctx, http.MethodGet, "/files/tree", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Read 实现 Files。
func (c *HTTPClient) Read(ctx context.Context, rel string) (workspace.FileContent, error) {
	ctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()
	var out workspace.FileContent
	err := c.fileJSON(ctx, http.MethodGet, filePath("content", rel), nil, &out)
	return out, err
}

// Stat 实现 Files。
func (c *HTTPClient) Stat(ctx context.Context, rel string) (FileInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()
	var out FileInfo
	err := c.fileJSON(ctx, http.MethodGet, filePath("stat", rel), nil, &out)
	return out, err
}

// Open 实现 Files。
func (c *HTTPClient) Open(ctx context.Context, rel string) (io.ReadCloser, int64, error) {
	resp, err := c.fileStream(ctx, http.MethodGet, filePath("raw", rel), nil)
	if err != nil {
		return nil, 0, err
	}
	return resp.Body, resp.ContentLength, nil
}

// Zip 实现 Files。
func (c *HTTPClient) Zip(ctx context.Context, rel string, w io.Writer) error {
	resp, err := c.fileStream(ctx, http.MethodGet, filePath("zip", rel), nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("沙盒打包 %s: %w", rel, err)
	}
	return nil
}

// Write 实现 Files。
func (c *HTTPClient) Write(ctx context.Context, rel string, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()
	return c.fileJSON(ctx, http.MethodPut, filePath("content", rel), bytes.NewReader(data), &FileWritten{})
}

// Create 实现 Files。r 归调用方：只读不关（HTTP 客户端会关掉可关闭的请求体，撞名重发时调用方还要
// 倒回再读）。
func (c *HTTPClient) Create(ctx context.Context, rel string, r io.Reader, limit int64) (int64, error) {
	var out FileWritten
	body := struct{ io.Reader }{r}
	if err := c.fileJSON(ctx, http.MethodPost, filePath("content", rel, "limit", strconv.FormatInt(limit, 10)), body, &out); err != nil {
		return 0, err
	}
	return out.Size, nil
}

// Mkdir 实现 Files。
func (c *HTTPClient) Mkdir(ctx context.Context, rel string) error {
	ctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()
	return c.fileJSON(ctx, http.MethodPost, filePath("dir", rel), nil, &FileWritten{})
}

// Delete 实现 Files。
func (c *HTTPClient) Delete(ctx context.Context, rel string) error {
	ctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()
	q := url.Values{"path": {rel}}
	return c.fileJSON(ctx, http.MethodDelete, "/files?"+q.Encode(), nil, &FileWritten{})
}

// fileJSON 发文件请求并解码 JSON 响应。
func (c *HTTPClient) fileJSON(ctx context.Context, method, path string, body io.Reader, out any) error {
	resp, err := c.fileStream(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("沙盒 %s %s: 解码响应: %w", method, path, err)
	}
	return nil
}

// fileStream 发文件请求，200 时交回响应（调用方关闭响应体）；其余状态码还原成 workspace 的错误。
func (c *HTTPClient) fileStream(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("构造请求: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("沙盒 %s %s: %w", method, path, err)
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	se := &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
	var sentinel error
	switch resp.StatusCode {
	case http.StatusNotFound:
		sentinel = fs.ErrNotExist
	case http.StatusConflict:
		sentinel = workspace.ErrExists
	case http.StatusRequestEntityTooLarge:
		sentinel = workspace.ErrTooLarge
	}
	if sentinel != nil {
		return nil, fmt.Errorf("%w: %w", sentinel, se)
	}
	return nil, fmt.Errorf("沙盒 %s %s: %w", method, path, se)
}
