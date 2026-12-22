package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/sandbox/sandboxtest"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/workspace"
)

// fakeAttachmentContext 是 会话→任务→批次 解析链的测试替身：会话 convC1 关联 taskID（可空 = 普通会话），
// 其它会话不存在。
type fakeAttachmentContext struct {
	taskID       string
	assignmentID string
}

// convC1 是替身里唯一存在的会话。
const convC1 = "c1c1c1c1-1111-2222-3333-444444444444"

func (f *fakeAttachmentContext) GetConversation(_ context.Context, id string) (conversation.Conversation, error) {
	if id != convC1 {
		return conversation.Conversation{}, fmt.Errorf("get conversation %s: %w", id, pgx.ErrNoRows)
	}
	return conversation.Conversation{ID: id, TaskID: f.taskID}, nil
}

func (f *fakeAttachmentContext) GetByID(_ context.Context, id string) (task.Task, error) {
	return task.Task{ID: id, AssignmentID: f.assignmentID, Sandbox: "main"}, nil
}

func newAttachmentTestServer(t *testing.T, sizeCap int64, ctx *fakeAttachmentContext) (*gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ws, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() }) // Windows 上打开着的目录句柄会让临时目录删不掉
	pool, _ := sandboxtest.Pool(t, "main")
	store := attachment.NewStore(ws, pool)
	r := gin.New()
	h := uploadAttachmentHandler(store, ctx, sizeCap,
		func(c *gin.Context) string { return c.PostForm("conversation_id") })
	r.POST("/attachments", h)
	return r, ws.Root()
}

// multipartBody 拼一段最小 multipart 表单（fields 依次为键值对，file 为文件字段）。
func multipartBody(filename, content string, fields map[string]string) string {
	var b strings.Builder
	for k, v := range fields {
		b.WriteString("--BOUND\r\nContent-Disposition: form-data; name=\"" + k + "\"\r\n\r\n" + v + "\r\n")
	}
	b.WriteString("--BOUND\r\nContent-Disposition: form-data; name=\"file\"; filename=\"" + filename + "\"\r\n")
	b.WriteString("Content-Type: application/octet-stream\r\n\r\n" + content + "\r\n--BOUND--\r\n")
	return b.String()
}

func postAttachment(r *gin.Engine, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/attachments", strings.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=BOUND")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestUploadAttachment_Pending 覆盖新会话流程：无 conversation_id → pending 暂存，
// 响应回 name/size/path/upload_id。
func TestUploadAttachment_Pending(t *testing.T) {
	r, _ := newAttachmentTestServer(t, 1<<20, &fakeAttachmentContext{})
	w := postAttachment(r, multipartBody("targets.txt", "192.168.1.1", nil))
	if w.Code != http.StatusCreated {
		t.Fatalf("应 201，得 %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `".staging/pending/`) || !strings.Contains(w.Body.String(), `"targets.txt"`) {
		t.Fatalf("响应应含 pending 路径与净化名: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"upload_id":"`) {
		t.Fatalf("pending 上传应回 upload_id: %s", w.Body.String())
	}
}

// TestUploadAttachment_ToInbox 会话已绑任务：解析链给 assignmentID，直落 inbox。
func TestUploadAttachment_ToInbox(t *testing.T) {
	ctx := &fakeAttachmentContext{taskID: "0f0e0d0c-1111-2222-3333-444444444444", assignmentID: "abababab-1111-2222-3333-444444444444"}
	r, _ := newAttachmentTestServer(t, 1<<20, ctx)
	w := postAttachment(r, multipartBody("dict.txt", "password", map[string]string{"conversation_id": convC1}))
	if w.Code != http.StatusCreated {
		t.Fatalf("应 201，得 %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), ctx.assignmentID) || !strings.Contains(w.Body.String(), "/inbox/") {
		t.Fatalf("应直落 inbox: %s", w.Body.String())
	}
}

// TestUploadAttachment_UnknownConversation：上传到不存在的会话 404。
func TestUploadAttachment_UnknownConversation(t *testing.T) {
	r, _ := newAttachmentTestServer(t, 1<<20, &fakeAttachmentContext{})
	w := postAttachment(r, multipartBody("dict.txt", "password", map[string]string{"conversation_id": "c0c0c0c0-1111-2222-3333-444444444444"}))
	if w.Code != http.StatusNotFound {
		t.Fatalf("会话不存在应 404，得 %d: %s", w.Code, w.Body.String())
	}
}

// TestUploadAttachment_PlainConversationToStaging：普通会话（没有任务）暂存，等随消息下发时落位。
func TestUploadAttachment_PlainConversationToStaging(t *testing.T) {
	r, _ := newAttachmentTestServer(t, 1<<20, &fakeAttachmentContext{})
	w := postAttachment(r, multipartBody("dict.txt", "password", map[string]string{"conversation_id": convC1}))
	if w.Code != http.StatusCreated || strings.Contains(w.Body.String(), "/inbox/") {
		t.Fatalf("普通会话应 201 且不落 inbox，得 %d: %s", w.Code, w.Body.String())
	}
}

// TestUploadAttachment_MissingFile：缺 file 字段 400。
func TestUploadAttachment_MissingFile(t *testing.T) {
	r, _ := newAttachmentTestServer(t, 1<<20, &fakeAttachmentContext{})
	body := "--BOUND\r\nContent-Disposition: form-data; name=\"conversation_id\"\r\n\r\nc1\r\n--BOUND--\r\n"
	w := postAttachment(r, body)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("缺 file 应 400，得 %d: %s", w.Code, w.Body.String())
	}
}

// TestUploadAttachment_Oversize413：文件本体超 sizeCap → 落盘层截断 → 413，
// 且盘上不残留半成品（暂存根被清干净）。
func TestUploadAttachment_Oversize413(t *testing.T) {
	r, root := newAttachmentTestServer(t, 8, &fakeAttachmentContext{}) // 上限 8 字节
	w := postAttachment(r, multipartBody("big.bin", "0123456789ABCDEF", nil))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限应 413，得 %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "附件超过上限") {
		t.Fatalf("错误体应说明上限: %s", w.Body.String())
	}
	if entries, err := filepath.Glob(filepath.Join(root, "**", "*")); err == nil { // root 是 api 本机的暂存目录
		for _, e := range entries {
			t.Fatalf("超限半成品应被清理，残留: %s", e)
		}
	}
}

// TestUploadAttachment_TotalBodyCapped：请求体上限管的是整个请求，不只是文件——取会话 ID 时
// 解析表单若在挂上限之前，任意大的表单字段会被全量接收（内存与临时文件）。
func TestUploadAttachment_TotalBodyCapped(t *testing.T) {
	r, _ := newAttachmentTestServer(t, 8, &fakeAttachmentContext{})
	big := strings.Repeat("x", multipartOverhead*2)
	w := postAttachment(r, multipartBody("a.txt", "x", map[string]string{"padding": big}))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("请求体超限应 413，得 %d: %s", w.Code, w.Body.String())
	}
}

// TestUploadAttachment_MalformedConversationID：表单里的会话 ID 不是 UUID → 400，不下沉成库错误 500。
func TestUploadAttachment_MalformedConversationID(t *testing.T) {
	r, _ := newAttachmentTestServer(t, 1<<20, &fakeAttachmentContext{})
	w := postAttachment(r, multipartBody("a.txt", "x", map[string]string{"conversation_id": "not-a-uuid"}))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("畸形会话 ID 应 400，得 %d: %s", w.Code, w.Body.String())
	}
}
