package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/framework/workgroup"
	"github.com/V3teran/liusha/internal/logx"
)

// ErrConversationTaskActive 表示会话关联任务仍在进行。
// 活跃作业不许删，只能先停：删了会话 = 扫描脱缰后台跑、UI 再停不掉、还在烧 token 的孤儿。
// Deleter 实现据此返回，handler 映射为 409。
var ErrConversationTaskActive = errors.New("会话关联任务进行中，请先停止再删除")

// sseLog 是 SSE 流的诊断 logger（连接/订阅/补历史/实时转发/退出全链路）。
// 包级构建一次（避免每连接触发 logx 全局写入的 race）。log.level 设为 debug 看逐帧。
var sseLog = logx.New("httpapi.sse")

// conversation_handler.go：会话式平台的 HTTP 入口。
//
//   - POST /conversations  发起会话扫描：建 conversation + task（assignment 派生），入队带 conversationID
//   - GET  /conversations            列表（UI 侧栏）
//   - GET  /conversations/:id/messages   回看（afterSeq 增量）
//   - GET  /conversations/:id/stream     SSE：补历史 + 实时推 agent 过程事件
//   - GET  /conversations/assistant-models  会话里可以给助手选的模型，与没人另选时谁来答
//   - PUT  /conversations/:id/assistant-model  这份会话给助手选的模型与思考深度
//
// 认证统一走 RequireAuth 的 liusha_session 会话 Cookie：SSE 的 EventSource 同源
// 自动带 Cookie，与普通端点同一路径，无特例。

// ConversationStarter 是发起会话扫描的窄接口（api 组件注入 *dispatch.Service：建 conversation + task + 入队带 conversationID）。
// refs 是这条消息引用的工作项（探索图节点编号）：新会话还没有任务，发起时不接受引用。
// assistant 是首条消息发出时给助手选的模型与思考深度（零值 = 跟随缺省）：新会话随首条消息建立，
// 这个选择只能跟着它来。
type ConversationStarter interface {
	StartConversation(ctx context.Context, brief string, attachments []attachment.Ref, scenario *string, askOnly bool, refs []string, assistant conversation.AssistantChoice) (conversationID, taskID string, err error)
}

// AssistantModelAPI 是会话给助手选模型的窄接口（api 组件注入 *dispatch.Service：它看得到模型配置）。
type AssistantModelAPI interface {
	// AssistantModelOptions 列出能选的模型与没人另选时谁来答。
	AssistantModelOptions(ctx context.Context) (conversation.AssistantModelOptions, error)
	// SetAssistantModel 核对并记下这份会话的选择：交回记下的选择与写入前后的选择（审计据此比出改了什么）。
	SetAssistantModel(ctx context.Context, conversationID string, choice conversation.AssistantChoice) (conversation.AssistantChoice, conversation.AssistantChoiceChange, error)
}

// WorkItemResolver 按编号取一个任务里的工作项，给消息引用（api 组件注入探索图存储）。
type WorkItemResolver interface {
	WorkItems(ctx context.Context, taskID string, ids []string) ([]workgroup.Ref, error)
}

// ConversationsAPI 是会话/消息读取窄接口（*conversation.Store 自动满足）。
type ConversationsAPI interface {
	ListConversations(ctx context.Context, f conversation.ListFilter) ([]conversation.Conversation, bool, error)
	CountConversations(ctx context.Context, f conversation.ListFilter) (int, error)
	GetConversation(ctx context.Context, id string) (conversation.Conversation, error)
	ListMessages(ctx context.Context, conversationID string, afterSeq int64, limit int) ([]conversation.Message, error)
}

// EventSubscription 是一次会话事件订阅（api 组件用 convstream.Subscription 适配）。
type EventSubscription interface {
	Events() <-chan []byte
	Close() error
}

// EventStream 订阅某会话的实时事件 channel（api 组件注入 redis-backed 适配器）。
type EventStream interface {
	Subscribe(ctx context.Context, conversationID string) EventSubscription
}

// StartRequest 是 POST /conversations 请求体。Attachments 是随首条消息提交的附件引用
// （上传端点已落位，服务端按会话合法根逐条校验后随任务落 inbox）。
type StartRequest struct {
	Brief       string           `json:"brief"`
	Attachments []attachment.Ref `json:"attachments"`
	// Scenario 是这条会话选定的场景，助手按它带着场景背景，消息若被判为要执行，所建的任务也用它：
	// 不带 → 沿用会话上一次选的，从没选过是缺省场景（缺省场景被停用、删除时为无场景）；空串 → 无场景；
	// 其余为场景 code（不可用 → 400）。带了选择就记在会话上，刷新、隔天再来仍是它。
	// 用指针区分「不带」与「显式选无场景」。
	Scenario *string `json:"scenario"`
	AskOnly  bool    `json:"ask_only"`
	// Refs 是引用的工作项（探索图节点编号）。引用是为了阅读与追溯，不代替正文；标题由服务端取定。
	Refs []string `json:"refs"`
	// AssistantChoice 是首条消息发出时给助手选的模型与思考深度（assistant_model 是模型配置里的一行，
	// 留空 = 跟随助手的模型池；assistant_reasoning_effort 留空 = 用那一行的缺省）。选不了 → 400。
	// 记在会话上，之后这份会话里助手的回答都照它。
	conversation.AssistantChoice
}

// maxAttachmentsPerMessage 是单条消息携带的附件数上界。扫描链路的 payload
// 只对用户文本做 rune 钳制，附件清单在校验之后拼接、直进 planner prompt
// ——条数在这里收口，有界是清单机制的前提。
const maxAttachmentsPerMessage = 10

// isEmptyMessage 判定一条消息是否为空：文本只有空白且不带附件。纯空白文本放进来
// 会建出空会话、落空白消息并白付一次意图分类调用，必须在边界拦下。
func isEmptyMessage(text string, refs []attachment.Ref) bool {
	return strings.TrimSpace(text) == "" && len(refs) == 0
}

// StartResponse 是 POST /conversations 响应：前端用 conversation_id 订阅 SSE。
type StartResponse struct {
	ConversationID string `json:"conversation_id"`
	TaskID         string `json:"task_id"`
}

// startConversationHandler 处理 POST /conversations：校验首条消息非空，发起会话（建会话、按需建任务并下发）。
// 会话的其它操作（消息、重命名、删除、事件流）都在 /conversations/:id 下，发起也挂在同一个资源上。
func startConversationHandler(api ConversationStarter) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req StartRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体不是合法的 JSON"})
			return
		}
		if isEmptyMessage(req.Brief, req.Attachments) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "brief 不能为空"})
			return
		}
		if len(req.Attachments) > maxAttachmentsPerMessage {
			c.JSON(http.StatusBadRequest, gin.H{"error": "单条消息最多携带 10 个附件"})
			return
		}
		if len(req.Refs) > 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "新会话还没有任务，没有可引用的工作项"})
			return
		}
		conversationID, taskID, err := api.StartConversation(c.Request.Context(), req.Brief, req.Attachments, req.Scenario, req.AskOnly, nil, req.AssistantChoice)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, StartResponse{ConversationID: conversationID, TaskID: taskID})
	}
}

// assistantModelOptionsHandler 处理 GET /conversations/assistant-models：对话输入框里「助手的模型」
// 那个选择器的事实——能选哪些，与没人另选时谁来答。
func assistantModelOptionsHandler(api AssistantModelAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		options, err := api.AssistantModelOptions(c.Request.Context())
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, options)
	}
}

// setAssistantModelHandler 处理 PUT /conversations/:id/assistant-model：这份会话给助手选的模型与
// 思考深度。body 的两个键与会话上的一样：{"assistant_model": "模型编号，空 = 跟随缺省",
// "assistant_reasoning_effort": "low / medium / high / max，空 = 那一行的缺省"}。选不了 → 400。
// 响应是记下的选择。它落库即生效，不随某条消息走：别的窗口里发来的提问、公开讨论触发的回答都照它。
// 成功后落操作审计（conversation.assistant_model_set，改了什么记在 changes 里）；内容没变不落。
func setAssistantModelHandler(api AssistantModelAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var choice conversation.AssistantChoice
		if err := c.ShouldBindJSON(&choice); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体不是合法的 JSON"})
			return
		}
		saved, change, err := api.SetAssistantModel(c.Request.Context(), c.Param("id"), choice)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		if changes := audit.Diff(change.Before, change.After); len(changes) > 0 {
			appendOpAudit(c, aud, audit.ActionConversationAssistantModelSet, "conversation", c.Param("id"), gin.H{"changes": changes})
		}
		c.JSON(http.StatusOK, saved)
	}
}

// FollowUpAPI 处理会话追加消息：落 user 消息后立即返回，意图分类/分流在服务端异步完成。
// intent 固定返回 "accepted"。扫描进行中/暂停中收到 action 指令的反馈由服务端异步
// 落时间线提示（意图闸内判），不经同步响应——请求路径零 LLM 调用、零状态判定。
type FollowUpAPI interface {
	HandleMessage(ctx context.Context, conversationID, content string, attachments []attachment.Ref, scenario *string, askOnly bool, refs, mentions []string) (intent string, err error)
}

// DiscussionPoster 是讨论发布之后的处理：被点到的工作成员公开回应，被点到的助手回答（*dispatch.Service
// 满足）。与 FollowUpAPI 分开声明：讨论入口的测试替身不必实现回应的分派。
type DiscussionPoster interface {
	DiscussionPosted(ctx context.Context, conversationID string, msg conversation.Message)
}

// FollowUpRequest 是 POST /conversations/:id/messages 请求体（Attachments 语义同 StartRequest）。
type FollowUpRequest struct {
	Content     string           `json:"content"`
	Attachments []attachment.Ref `json:"attachments"`
	// Scenario 只在会话尚未绑定任务时生效（语义同 StartRequest.Scenario）；已绑定任务的会话沿用任务自己的场景。
	Scenario *string  `json:"scenario"`
	AskOnly  bool     `json:"ask_only"`
	Refs     []string `json:"refs"`
	// Mentions 是这条消息点到的成员（成员代码）。点名是投递地址：被点到的工作成员按消息的用途回应
	// 或处理，所以任何用途下都可以带。
	Mentions []string `json:"mentions"`
}

func followUpHandler(api FollowUpAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		conversationID := c.Param("id")
		var req FollowUpRequest
		if err := c.ShouldBindJSON(&req); err != nil || isEmptyMessage(req.Content, req.Attachments) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "消息内容不能为空"})
			return
		}
		if len(req.Attachments) > maxAttachmentsPerMessage {
			c.JSON(http.StatusBadRequest, gin.H{"error": "单条消息最多携带 10 个附件"})
			return
		}
		refs, err := workgroup.NormalizeRefIDs(req.Refs)
		if err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		intent, err := api.HandleMessage(c.Request.Context(), conversationID, req.Content, req.Attachments, req.Scenario, req.AskOnly, refs, req.Mentions)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"intent": intent})
	}
}

// ConversationDeleter 删除会话及其消息（*dispatch.Service 满足），返回被删的会话——行已经不在了，
// 操作审计靠它说清删的是哪一个。小接口、可选注册。
type ConversationDeleter interface {
	DeleteConversation(ctx context.Context, id string) (conversation.Conversation, error)
}

// deleteConversationHandler 处理 DELETE /conversations/:id：删会话+消息（不动 scan/finding 成果），
// 成功后落操作审计（conversation.delete）。
// 关联任务仍在跑时返回 409（ErrConversationTaskActive）——后端兜底「先停后删」，前端守卫可被绕过，
// 不变量必须在服务端把守，否则单次删除就能制造停不掉的孤儿扫描。
func deleteConversationHandler(api ConversationDeleter, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		deleted, err := api.DeleteConversation(c.Request.Context(), id)
		if err != nil {
			if errors.Is(err, ErrConversationTaskActive) {
				c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "task_active": true})
				return
			}
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionConversationDelete, "conversation", id, conversationAuditMeta(deleted))
		c.JSON(http.StatusOK, gin.H{"deleted": true})
	}
}

// conversationAuditMeta 是被删对话在操作审计详情里的写法：靠标题认得出删的是哪一个，关联了
// 任务的再带上任务编号（任务本身保留，只是不再连着对话）。
func conversationAuditMeta(c conversation.Conversation) gin.H {
	meta := gin.H{}
	if c.Title != "" {
		meta["title"] = c.Title
	}
	if c.TaskID != "" {
		meta["task_id"] = c.TaskID
	}
	return meta
}

// maxConversationTitleRunes 手动重命名标题上限（rune 计）。与 dispatch.BriefTitle 自动摘要的 40 留同量级余量。
const maxConversationTitleRunes = 80

// ConversationRenamer 重命名会话标题（*conversation.Store 满足；改过的标题记为人工，自动生成的
// 标题不再覆盖）。小接口、可选注册（同 Deleter）。
type ConversationRenamer interface {
	SetTitle(ctx context.Context, id, title string) error
}

// renameConversationHandler 处理 PATCH /conversations/:id：改标题。
// body: {"title": "..."}。标题不能为空白：空标题在列表里只能显示一串 ID，原标题也就丢了。
func renameConversationHandler(api ConversationRenamer) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body struct {
			Title string `json:"title"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效请求体：" + err.Error()})
			return
		}
		title := strings.TrimSpace(body.Title)
		if title == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "标题不能为空"})
			return
		}
		if len([]rune(title)) > maxConversationTitleRunes {
			c.JSON(http.StatusBadRequest, gin.H{"error": "标题过长"})
			return
		}
		if err := api.SetTitle(c.Request.Context(), c.Param("id"), title); err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"title": title})
	}
}

// listConversationsHandler 处理 GET /conversations?limit=&offset=&source=&search=：分页会话列表（UI 侧栏翻页）。
// source / search 可选，空则不过滤——过滤下沉到 SQL，保证分页边界与「当前过滤下的
// 总条数」一致（若由前端在已分页的单页结果上再过滤，其它页搜不到，页码和条数也对不上）。
// source ∈ {direct,proxy}：前端「人工下发 / 代理捕获」双 tab（普通会话归 direct 侧，见 store）。
// has_more：本页拉满 limit+1 条时才可能有下一页（store 已裁剪到 limit，见 ListConversations）。
// maxConversationListLimit 与 conversation.Store maxListLimit 一致（两层钳制数值契约）。
const maxConversationListLimit = 500

func listConversationsHandler(api ConversationsAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		source, ok := sourceParam(c)
		if !ok {
			return
		}
		limit := parseLimit(c, 30)
		if limit > maxConversationListLimit {
			limit = maxConversationListLimit
		}
		f := conversation.ListFilter{Source: source, Search: c.Query("search"), Limit: limit, Offset: parseOffset(c)}
		convs, hasMore, err := api.ListConversations(c.Request.Context(), f)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		total, err := api.CountConversations(c.Request.Context(), f)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		if convs == nil {
			convs = []conversation.Conversation{} // 空集序列化为 []，与 messages 口径一致
		}
		c.JSON(http.StatusOK, gin.H{"conversations": convs, "has_more": hasMore, "total": total})
	}
}

// getConversationHandler 处理 GET /conversations/:id：单个会话（标题、关联任务等）。不存在 404。
func getConversationHandler(api ConversationsAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		conv, err := api.GetConversation(c.Request.Context(), c.Param("id"))
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, conv)
	}
}

// messagesHandler 处理 GET /conversations/:id/messages：回看（after_seq 增量）。
func messagesHandler(api ConversationsAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		conversationID := c.Param("id")
		msgs, err := api.ListMessages(c.Request.Context(), conversationID, parseAfterSeq(c), parseLimit(c, 500))
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		// nil 切片序列化为 null——零消息会话（种子/普通会话）会让前端分页器在 null 上炸掉、
		// 整个会话打不开。归一为空数组（对齐 content-types/traffic 的口径）。
		if msgs == nil {
			msgs = []conversation.Message{}
		}
		c.JSON(http.StatusOK, gin.H{"messages": msgs})
	}
}

// streamHandler 处理 GET /conversations/:id/stream：SSE 推 agent 过程事件。
//
// 时序去重：先订阅（缓冲实时事件）→ 补历史到 lastSeq → 放出实时，按 seq>lastSeq 过滤。
// seq 单调，天然去重补历史与实时的重叠部分；断线重连带 Last-Event-ID / after_seq 续读。
func streamHandler(convs ConversationsAPI, stream EventStream) gin.HandlerFunc {
	return func(c *gin.Context) {
		conversationID := c.Param("id")
		ctx := c.Request.Context()
		afterSeq := parseAfterSeq(c)
		sseLog.Info().Str("conv", conversationID).Int64("after_seq", afterSeq).Msg("SSE 连接建立")

		// 1. 设置 SSE 响应头
		setupSSEHeaders(c)

		// 2. 验证 Flusher 支持
		flusher, ok := validateFlusher(c, conversationID)
		if !ok {
			return
		}

		// 3. 订阅实时事件（先订阅，避免补历史与订阅之间漏事件）
		sub := stream.Subscribe(ctx, conversationID)
		defer func() { _ = sub.Close() }()
		sseLog.Debug().Str("conv", conversationID).Msg("SSE: 已订阅 redis channel")

		// 4. 补发历史消息
		lastSeq, err := replayHistory(ctx, c, convs, conversationID, afterSeq, flusher)
		if err != nil {
			return
		}

		// 只确认完整历史区间，而不是任意到达的一条实时消息。
		writeSSEEvent(c.Writer, "checkpoint", []byte(strconv.FormatInt(lastSeq, 10)))
		flusher.Flush()

		// 5. 实时转发事件流
		forwardRealtimeEvents(ctx, c, sub, conversationID, lastSeq, flusher)
	}
}

// writeSSEMessage 把 message 序列化成 SSE 帧（id=seq 支持 Last-Event-ID 重连）。
func writeSSEMessage(w http.ResponseWriter, seq int64, m conversation.Message) {
	payload, err := json.Marshal(m)
	if err != nil {
		return
	}
	writeSSERaw(w, seq, payload)
}

// writeSSERaw 写一帧 SSE：id: {seq}\ndata: {json}\n\n。
func writeSSERaw(w http.ResponseWriter, seq int64, payload []byte) {
	_, _ = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", seq, payload)
}

// writeSSEEvent 写一帧命名 SSE：event: {name}\ndata: {json}\n\n（无 id，不参与 Last-Event-ID 续传）。
// 用于流式推理增量等瞬时帧——前端按事件名单独监听，不混入默认 message 流的 seq 去重。
func writeSSEEvent(w http.ResponseWriter, name string, payload []byte) {
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, payload)
}

func parseLimit(c *gin.Context, def int) int {
	if v := c.Query("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

// parseOffset 取分页偏移（GET /conversations?offset=）。缺失/非法/负数 → 0（首页）。
func parseOffset(c *gin.Context) int {
	if v := c.Query("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// parseAfterSeq 取增量起点：优先 Last-Event-ID（SSE 重连自动带），回退 after_seq query。
func parseAfterSeq(c *gin.Context) int64 {
	if v := c.GetHeader("Last-Event-ID"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	if v := c.Query("after_seq"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return 0
}
