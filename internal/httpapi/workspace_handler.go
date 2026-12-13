package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/V3teran/liusha/internal/workspace"
)

// WorkspaceFileAPI 是任务文件面的窄接口（*taskfiles.Router 满足）：任务文件在任务所属沙盒的盘上，
// 附件暂存在 api 本机，路由由实现方做。
type WorkspaceFileAPI interface {
	// Tree 返回整棵树；unreachable 是读不到树的沙盒（树里暂缺它们的文件）。
	Tree(ctx context.Context) (entries []workspace.Entry, unreachable []string, err error)
	Read(ctx context.Context, rel string) (workspace.FileContent, error)
	Write(ctx context.Context, rel string, data []byte) error
	Create(ctx context.Context, rel string, data []byte) error
	Mkdir(ctx context.Context, rel string) error
	Delete(ctx context.Context, rel string) error
	Open(ctx context.Context, rel string) (io.ReadCloser, int64, error)
	Zip(ctx context.Context, rel string, w io.Writer) error
}

// WorkspaceLabelsAPI 给工作区的批次 / 任务目录取显示名（*task.Store 满足）：返回 ID → 显示名，
// 查不到的 ID 不出现。
type WorkspaceLabelsAPI interface {
	DirectoryLabels(ctx context.Context, assignmentIDs, taskIDs []string) (map[string]string, map[string]string, error)
}

const maxUploadBytes = 8 << 20 // 8 MiB：写入口的内容上限

// refuseStaging 拦下往顶层的点前缀目录里写的操作（新建、改写、建目录、删除），回 400。
// 那里是系统自己的中转层（命令执行的暂存根、附件暂存区），操作员的文件接口对它们只读：
// 读与下载不拦——附件经下载通道取回；系统自己（附件包）照常读写。
func refuseStaging(c *gin.Context) bool {
	if !workspace.IsStagingPath(c.Query("path")) {
		return false
	}
	respondErr(c, http.StatusBadRequest, workspace.ErrStagingReadOnly)
	return true
}

// treeEntry 是目录树的一项：工作区条目 + 显示名（批次目录 = 批次标题，任务目录 = 任务目标；
// 其余为空）。显示名随树下发，前端据此显示与搜索，不必为了取名字另拉全量任务。
type treeEntry struct {
	workspace.Entry
	Label string `json:"label,omitempty"`
}

// getWorkspaceTreeHandler 处理 GET /workspaces/tree：整棵工作区文件树（顶层批次目录按活动时间
// 最新在前），批次 / 任务目录带显示名。labels 为 nil 或取名失败时照常返回树（只是没有显示名）。
func getWorkspaceTreeHandler(api WorkspaceFileAPI, labels WorkspaceLabelsAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		entries, unreachable, err := api.Tree(c.Request.Context())
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		out := make([]treeEntry, 0, len(entries))
		for _, e := range entries {
			out = append(out, treeEntry{Entry: e})
		}
		if labels != nil {
			labelTree(c.Request.Context(), labels, out)
		}
		// unreachable：连不上的沙盒，树里暂缺它们的文件（页面据此提示，不当成文件没了）
		c.JSON(http.StatusOK, gin.H{"entries": out, "unreachable": nonNil(unreachable)})
	}
}

// labelTree 给批次（第一层）与任务（第二层）目录填显示名。工作区布局是 <批次ID>/<任务ID>/…，
// 不是 UUID 的目录名不查询（手工建的目录、游离文件）。
func labelTree(ctx context.Context, labels WorkspaceLabelsAPI, entries []treeEntry) {
	var assignmentIDs, taskIDs []string
	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		segs := strings.Split(strings.TrimSuffix(e.Path, "/"), "/")
		id := segs[len(segs)-1]
		if _, err := uuid.Parse(id); err != nil {
			continue
		}
		switch len(segs) {
		case 1:
			assignmentIDs = append(assignmentIDs, id)
		case 2:
			taskIDs = append(taskIDs, id)
		}
	}
	if len(assignmentIDs) == 0 && len(taskIDs) == 0 {
		return
	}
	asgLabels, taskLabels, err := labels.DirectoryLabels(ctx, assignmentIDs, taskIDs)
	if err != nil {
		apiLog.Warn().Err(err).Msg("取工作区目录显示名失败（目录按 ID 显示）")
		return
	}
	for i, e := range entries {
		if !e.IsDir {
			continue
		}
		segs := strings.Split(strings.TrimSuffix(e.Path, "/"), "/")
		switch len(segs) {
		case 1:
			entries[i].Label = asgLabels[segs[0]]
		case 2:
			entries[i].Label = taskLabels[segs[1]]
		}
	}
}

// getWorkspaceFileHandler 处理 GET /workspaces/content?path=：读文件。
// 二进制以 base64 返回并标记 binary（前端禁用编辑）。
func getWorkspaceFileHandler(api WorkspaceFileAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		fc, err := api.Read(c.Request.Context(), c.Query("path"))
		if err != nil {
			respondErr(c, http.StatusNotFound, err)
			return
		}
		c.JSON(http.StatusOK, fc)
	}
}

// getWorkspaceRawHandler 处理 GET /workspaces/raw?path=：下载通道。
// 文件原样字节流（Content-Disposition 附件）；目录打包为 zip 流式输出。
func getWorkspaceRawHandler(api WorkspaceFileAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		rel := c.Query("path")
		// 下载文件名取末段；目录路径以 / 结尾，先去尾斜杠再取（否则目录一律得到空名）。
		base := path.Base(strings.TrimSuffix(rel, "/"))
		if base == "." || base == "/" || base == "" {
			base = "workspace"
		}
		// 目录 → zip 流。ZipTo 在写出任何字节前校验目录存在性：此时失败仍可回真实状态码；
		// 已开始输出后的失败只能截断连接，必须留痕（客户端只会看到损坏的下载）。
		if strings.HasSuffix(rel, "/") {
			c.Header("Content-Type", "application/zip")
			c.Header("Content-Disposition", attachmentDisposition(base+".zip"))
			if err := api.Zip(c.Request.Context(), rel, c.Writer); err != nil {
				if !c.Writer.Written() {
					c.Writer.Header().Del("Content-Disposition")
					respondErr(c, http.StatusNotFound, err)
					return
				}
				apiLog.Warn().Err(err).Str("path", rel).Msg("目录打包中途失败，下载已截断")
				_ = c.Error(err)
			}
			return
		}
		// 文件 → 原样字节流
		f, size, err := api.Open(c.Request.Context(), rel)
		if err != nil {
			respondErr(c, http.StatusNotFound, err)
			return
		}
		defer func() { _ = f.Close() }()
		c.Header("Content-Disposition", attachmentDisposition(base))
		c.DataFromReader(http.StatusOK, size, "application/octet-stream", f, nil)
	}
}

// putWorkspaceFileHandler 处理 PUT /workspaces/content?path=：创建/覆盖
// 文件（body 为原始字节；query dir=1 时创建目录）。
func putWorkspaceFileHandler(api WorkspaceFileAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		if refuseStaging(c) {
			return
		}
		rel := c.Query("path")
		if c.Query("dir") == "1" {
			if err := api.Mkdir(c.Request.Context(), rel); err != nil {
				respondErr(c, http.StatusBadRequest, err)
				return
			}
			c.JSON(http.StatusOK, gin.H{"path": rel, "created": "dir"})
			return
		}
		data, err := io.ReadAll(io.LimitReader(c.Request.Body, maxUploadBytes+1))
		if err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		if len(data) > maxUploadBytes {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "内容超过 8MiB 上限"})
			return
		}
		if err := api.Write(c.Request.Context(), rel, data); err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"path": rel, "size": len(data)})
	}
}

// postWorkspaceFileHandler 处理 POST /workspaces/content?path=：新建文件（body 为原始字节，可为空）。
// 与 PUT 的创建或覆盖不同，同名文件或目录已存在即 409、原内容不动——页面的「新建文件」走这里。
func postWorkspaceFileHandler(api WorkspaceFileAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		if refuseStaging(c) {
			return
		}
		rel := c.Query("path")
		data, err := io.ReadAll(io.LimitReader(c.Request.Body, maxUploadBytes+1))
		if err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		if len(data) > maxUploadBytes {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "内容超过 8MiB 上限"})
			return
		}
		if err := api.Create(c.Request.Context(), rel, data); err != nil {
			if errors.Is(err, workspace.ErrExists) {
				respondErr(c, http.StatusConflict, fmt.Errorf("%s 已存在，换一个名字或直接打开它编辑", rel))
				return
			}
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		c.JSON(http.StatusCreated, gin.H{"path": rel, "size": len(data)})
	}
}

// deleteWorkspacePathHandler 处理 DELETE /workspaces?path=：删文件/目录
// （目录递归；工作区根目录受保护）。
func deleteWorkspacePathHandler(api WorkspaceFileAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		if refuseStaging(c) {
			return
		}
		if err := api.Delete(c.Request.Context(), c.Query("path")); err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"deleted": c.Query("path")})
	}
}

// attachmentDisposition 生成下载头：文件名经 RFC 2231 编码——工作区允许中文与带引号的名字，
// 直接拼进 filename="…" 会产生非法头（引号截断、非 ASCII 字节）。
func attachmentDisposition(filename string) string {
	return mime.FormatMediaType("attachment", map[string]string{"filename": filename})
}
