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

	"github.com/V3teran/liusha/internal/audit"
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
// 文件（body 为原始字节；query dir=1 时创建目录）。成功后落操作审计。
func putWorkspaceFileHandler(api WorkspaceFileAPI, aud OpAudit, labels WorkspaceLabelsAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		if refuseStaging(c) {
			return
		}
		ctx, rel := c.Request.Context(), c.Query("path")
		if c.Query("dir") == "1" {
			if err := api.Mkdir(ctx, rel); err != nil {
				respondErr(c, http.StatusBadRequest, err)
				return
			}
			appendOpAudit(c, aud, audit.ActionWorkspaceDirCreate, "workspace_dir", rel, workspaceAuditMeta(ctx, labels, rel))
			c.JSON(http.StatusOK, gin.H{"path": rel, "created": "dir"})
			return
		}
		data, ok := readUpload(c)
		if !ok {
			return
		}
		if err := api.Write(ctx, rel, data); err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionWorkspaceFileSet, "workspace_file", rel, workspaceWriteMeta(ctx, labels, rel, len(data)))
		c.JSON(http.StatusOK, gin.H{"path": rel, "size": len(data)})
	}
}

// readUpload 读完写入口的请求体；读不了时已回错误，返回 false。
func readUpload(c *gin.Context) ([]byte, bool) {
	// 8 MiB 超过 /api 的缺省请求体上限：从原请求体起算按本端点的上限包一层，超限在读取时即报错，
	// 不会先把超出的内容读进内存再判断。
	limitBody(c, maxUploadBytes)
	data, err := io.ReadAll(c.Request.Body)
	if err == nil {
		return data, true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "内容超过 8MiB 上限"})
		return nil, false
	}
	respondErr(c, http.StatusBadRequest, err)
	return nil, false
}

// postWorkspaceFileHandler 处理 POST /workspaces/content?path=：新建文件（body 为原始字节，可为空）。
// 与 PUT 的创建或覆盖不同，同名文件或目录已存在即 409、原内容不动——页面的「新建文件」走这里。
// 成功后落操作审计。
func postWorkspaceFileHandler(api WorkspaceFileAPI, aud OpAudit, labels WorkspaceLabelsAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		if refuseStaging(c) {
			return
		}
		ctx, rel := c.Request.Context(), c.Query("path")
		data, ok := readUpload(c)
		if !ok {
			return
		}
		if err := api.Create(ctx, rel, data); err != nil {
			if errors.Is(err, workspace.ErrExists) {
				respondErr(c, http.StatusConflict, fmt.Errorf("%s 已存在，换一个名字或直接打开它编辑", rel))
				return
			}
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionWorkspaceFileCreate, "workspace_file", rel, workspaceWriteMeta(ctx, labels, rel, len(data)))
		c.JSON(http.StatusCreated, gin.H{"path": rel, "size": len(data)})
	}
}

// deleteWorkspacePathHandler 处理 DELETE /workspaces?path=：删文件/目录
// （目录递归；工作区根目录受保护），成功后落操作审计（workspace_file.delete）。
func deleteWorkspacePathHandler(api WorkspaceFileAPI, aud OpAudit, labels WorkspaceLabelsAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		if refuseStaging(c) {
			return
		}
		rel := c.Query("path")
		if err := api.Delete(c.Request.Context(), rel); err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionWorkspaceFileDelete, "workspace_file", rel,
			workspaceAuditMeta(c.Request.Context(), labels, rel))
		c.JSON(http.StatusOK, gin.H{"deleted": rel})
	}
}

// workspaceWriteMeta 是一次工作空间写入（新建文件、保存文件）在操作审计详情里的内容：写入的字节数，
// 加上路径所在批次目录与任务目录的显示名（见 workspaceAuditMeta）。
func workspaceWriteMeta(ctx context.Context, labels WorkspaceLabelsAPI, rel string, size int) gin.H {
	meta := gin.H{"size": size}
	for k, v := range workspaceAuditMeta(ctx, labels, rel) {
		meta[k] = v
	}
	return meta
}

// workspaceAuditMeta 是路径所在的批次目录与任务目录的显示名——路径里只有编号，认不出是哪个任务的
// 产物。路径不在任何批次、任务目录下（工作区根下的散文件）或取名失败时返回 nil：是哪一个由路径
// 本身说清。
func workspaceAuditMeta(ctx context.Context, labels WorkspaceLabelsAPI, rel string) gin.H {
	assignmentID, taskID := dirIDs(rel)
	if labels == nil || assignmentID == "" {
		return nil
	}
	var taskIDs []string
	if taskID != "" {
		taskIDs = []string{taskID}
	}
	asgLabels, taskLabels, err := labels.DirectoryLabels(ctx, []string{assignmentID}, taskIDs)
	if err != nil {
		apiLog.Warn().Err(err).Msg("取工作区目录显示名失败（审计详情里只有路径）")
		return nil
	}
	meta := gin.H{}
	if title := asgLabels[assignmentID]; title != "" {
		meta["batch"] = audit.Preview(title)
	}
	if goal := taskLabels[taskID]; goal != "" {
		meta["task"] = audit.Preview(goal)
	}
	if len(meta) == 0 {
		return nil
	}
	return meta
}

// dirIDs 取一条路径所在的批次目录与任务目录：工作区布局是 <批次ID>/<任务ID>/…，第一段是批次
// 编号、第二段是任务编号。第一段不是 UUID（手工建的目录、工作区根下的散文件）就都不算：任务
// 目录只在批次目录之下。
func dirIDs(rel string) (assignmentID, taskID string) {
	segs := strings.Split(strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/"), "/")
	if _, err := uuid.Parse(segs[0]); err != nil {
		return "", ""
	}
	assignmentID = segs[0]
	if len(segs) > 1 {
		if _, err := uuid.Parse(segs[1]); err == nil {
			taskID = segs[1]
		}
	}
	return assignmentID, taskID
}

// attachmentDisposition 生成下载头：文件名经 RFC 2231 编码——工作区允许中文与带引号的名字，
// 直接拼进 filename="…" 会产生非法头（引号截断、非 ASCII 字节）。
func attachmentDisposition(filename string) string {
	return mime.FormatMediaType("attachment", map[string]string{"filename": filename})
}
