// Package httpapi: 模型配置 CRUD handler（前端「模型」页，/models 系列）。
//
// 两资源：llm_provider（provider 注册表）/ llm_pool_member（调用者角色 → 有序成员）。写路径一律
// 走 llmstore（落 DB + redis 广播失效），各进程的 llm.Router 下一次 For(role) 即读到最新成员表，
// 绝不直穿底层 store。
//
// 路由模型：调用者角色（planner / executor / evaluator / monitor / compaction / distill / assistant）
// 经自己那份模型池取 provider；每个成员带一个顺位，小的先用，同一顺位并行分担负载，下一顺位
// 只在前一顺位整体不可用时启用。没配自己那份池的角色落在 default 池上。
//
// API Key：前端直填明文，handler 用 cryptx.Cipher 加密成
// EncryptedAPIKey 才交给 llmstore 落库——本包是唯一见到明文的 Go 层（仅在这次请求处理
// 期间持有，不落任何字段/日志）。请求体 api_key 留空 = 不改动已存密钥（编辑时的默认行为）；
// 已存的密钥只属于它原来那家服务，地址换了主机或端口而没有重填时不给沿用
// （llmconfig.StoredKeyError，400）。响应用 key_present 提示「是否已设置」，绝不回显明文或密文。
//
// 操作审计：每个写操作成功后落一条（Deps.OpAudit）。密钥换了、带密钥的请求被指到别的地址，
// 事后要查得到是谁做的；审计详情里只有名称、地址、模型名与密钥的情形（key_state），密钥本身
// 与它的尾号不进审计。

package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/V3teran/liusha/internal/audit"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmconfig"
)

// KeyEncrypter 加密前端直填的明文 API Key（*cryptx.Cipher 自动满足）。
type KeyEncrypter interface {
	Encrypt(plaintext string) ([]byte, error)
}

// ModelAPI 是模型配置 CRUD 依赖的窄接口；*llmstore.Store 自动满足。
// 读经多级缓存 / 直穿 DB、写经失效广播的语义全在 llmstore 内，handler 只做 HTTP 编解码 + 校验。
type ModelAPI interface {
	// provider
	ListProviders(ctx context.Context, onlyEnabled bool) ([]llmconfig.Provider, error)
	ProviderByCode(ctx context.Context, code string) (llmconfig.Provider, error)
	CreateProvider(ctx context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error)
	UpdateProvider(ctx context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error)
	DeleteProvider(ctx context.Context, code string) (llmconfig.Provider, error)
	// 模型池（角色 → 有序成员）
	ListPoolMembers(ctx context.Context) ([]llmconfig.PoolMember, error)
	SetPool(ctx context.Context, role string, members []llmconfig.PoolMemberParams) ([]llmconfig.PoolMember, error)
	ClearPool(ctx context.Context, role string) ([]llmconfig.PoolMember, error)
	// 检索模型配置（单行）
	RetrievalModel(ctx context.Context) (llmconfig.RetrievalModel, error)
	SetRetrievalModel(ctx context.Context, p llmconfig.RetrievalParams) (llmconfig.RetrievalModel, error)
	ClearRetrievalKey(ctx context.Context) (bool, error)
}

// AccountPeers 是保存 provider 时的一个可选能力：认出与某一行同一个账号（服务地址与密钥都
// 相同）的其它 provider。据此提示「同一账号上声明的在途上限不一致」——上限按账号合并、取其中
// 较小者生效，两行填得不一样时，某一行写的数不会单独生效。
//
// 由 api 组件注入 *llmstore.AccountLookup（密钥解密在那一侧）。缺这个能力时保存照常成功，只是
// 没有这条提示。
type AccountPeers interface {
	SameAccount(ctx context.Context, code string) []llmconfig.Provider
}

// ── 操作审计的详情 ────────────────────────────────────────────────────

// 审计详情里 key_state 的取值：这次写入之后密钥的情形。密钥本身（明文、密文、尾号）一律不进
// 审计——审计回答的是「谁在什么时候把带密钥的请求指到了哪里、动没动密钥」，不是密钥是什么。
const (
	keySet     = "set"     // 换上了新密钥
	keyKept    = "kept"    // 沿用已存的密钥
	keyCleared = "cleared" // 清掉了原先的密钥
	keyNone    = "none"    // 没有密钥：本来就没有，这次也没设
)

// keyStateOf 由「这次请求带没带密钥」「写之前有没有」「写之后有没有」定密钥的情形。
func keyStateOf(provided, hadBefore, hasAfter bool) string {
	switch {
	case provided:
		return keySet
	case hasAfter:
		return keyKept
	case hadBefore:
		return keyCleared
	default:
		return keyNone
	}
}

// putURL 把一个地址写进审计详情：去掉账号密码与查询串（见 audit.URL）；不是地址的值不记。
func putURL(meta gin.H, key, raw string) {
	if u := audit.URL(raw); u != "" {
		meta[key] = u
	}
}

// providerAuditMeta 是 provider 的写操作进审计详情的内容：认得出是哪一行（显示名称）、请求
// 发往哪里、用哪个模型、启没启用、密钥动没动。keyState 为空表示这次操作不涉及密钥的去留
// （删除：那一行连同密钥一起没了）。
func providerAuditMeta(p llmconfig.Provider, keyState string) gin.H {
	meta := gin.H{"name": p.DisplayName, "type": p.Type, "model": p.DefaultModel, "enabled": p.Enabled}
	putURL(meta, "base_url", p.BaseURL)
	if keyState != "" {
		meta["key_state"] = keyState
	}
	return meta
}

// poolAuditMeta 是模型池的写操作进审计详情的内容：成员按顺位列出，带 provider 的显示名称——
// 编号在审计页的行内认不出是谁。取不到名称（读列表失败）时只列编号。
func poolAuditMeta(ctx context.Context, api ModelAPI, members []llmconfig.PoolMember) gin.H {
	names := providerNames(ctx, api, members)
	sorted := slices.Clone(members)
	slices.SortFunc(sorted, func(a, b llmconfig.PoolMember) int {
		if a.Tier != b.Tier {
			return a.Tier - b.Tier
		}
		return strings.Compare(a.ProviderCode, b.ProviderCode)
	})
	list := make([]gin.H, 0, len(sorted))
	for _, m := range sorted {
		item := gin.H{"provider_code": m.ProviderCode, "tier": m.Tier}
		if name := names[m.ProviderCode]; name != "" {
			item["name"] = name
		}
		list = append(list, item)
	}
	return gin.H{"members": list}
}

// providerNames 取这些成员的 provider 显示名称（编号 → 名称）。读失败只记日志、返回空表：
// 审计不因为取不到名称就不落。
func providerNames(ctx context.Context, api ModelAPI, members []llmconfig.PoolMember) map[string]string {
	names := make(map[string]string, len(members))
	for _, m := range members {
		names[m.ProviderCode] = ""
	}
	if len(names) == 0 {
		return names
	}
	providers, err := api.ListProviders(ctx, false)
	if err != nil {
		apiLog.Warn().Err(err).Msg("取 provider 显示名称失败（审计详情里只列编号）")
		return names
	}
	for _, p := range providers {
		if _, ok := names[p.Code]; ok {
			names[p.Code] = p.DisplayName
		}
	}
	return names
}

// ── provider ──────────────────────────────────────────────────────────

// listProvidersHandler 处理 GET /models/providers（全量，含 disabled，供路由绑定选择器一次拉全）。
func listProvidersHandler(api ModelAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := api.ListProviders(c.Request.Context(), false)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		out := make([]gin.H, 0, len(rows))
		for _, p := range rows {
			out = append(out, providerJSON(p))
		}
		c.JSON(http.StatusOK, gin.H{"providers": out})
	}
}

// getProviderHandler 处理 GET /models/providers/:code（单条读走 ProviderByCode 多级缓存）。
func getProviderHandler(api ModelAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		p, err := api.ProviderByCode(c.Request.Context(), c.Param("code"))
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"provider": providerJSON(p)})
	}
}

// providerBody 是 POST/PUT provider 的请求体。api_key 是前端直填的明文，仅本次请求
// 内存活，handler 加密后即弃；编辑时留空 = 不改动已存密钥。
// code 只在 POST 时可选携带（脚本/导入场景指定标识，缺省由系统生成 UUID）；PUT 的
// 标识只认路径，请求体携带且与路径不一致时拒绝，避免改错对象。
type providerBody struct {
	Code             string `json:"code"`
	Type             string `json:"type"`
	BaseURL          string `json:"base_url"`
	DefaultModel     string `json:"default_model"`
	APIKey           string `json:"api_key"`
	AuthScheme       string `json:"auth_scheme"`        // 空 = 协议标准方式
	OutputLimitParam string `json:"output_limit_param"` // 空 = max_tokens
	MaxTokens        int    `json:"max_tokens"`
	ReasoningEffort  string `json:"reasoning_effort"` // 空 = 不设置（按模型默认）
	SupportsTools    bool   `json:"supports_tools"`
	SupportsVision   bool   `json:"supports_vision"`
	ContextWindow    int    `json:"context_window"`
	Concurrency      *int   `json:"concurrency"` // 账号同时在途上限（0 = 不限）；不带 = 用缺省值
	DisplayName      string `json:"display_name"`
	Description      string `json:"description"`
	SortOrder        int    `json:"sort_order"`
	Enabled          bool   `json:"enabled"`
}

// params 把请求体组装为落库入参：明文密钥在此加密（留空 = 沿用已存密钥）。
func (b providerBody) params(code string, enc KeyEncrypter) (llmconfig.ProviderParams, error) {
	p := llmconfig.ProviderParams{
		Code: code, Type: b.Type, BaseURL: b.BaseURL, DefaultModel: b.DefaultModel,
		AuthScheme: b.AuthScheme, OutputLimitParam: b.OutputLimitParam,
		MaxTokens: b.MaxTokens, ReasoningEffort: b.ReasoningEffort,
		SupportsTools: b.SupportsTools, SupportsVision: b.SupportsVision, ContextWindow: b.ContextWindow,
		DisplayName: strings.TrimSpace(b.DisplayName), Description: b.Description, SortOrder: b.SortOrder, Enabled: b.Enabled,
	}
	// 0 在这里是合法值（不限），所以「没带这个字段」与「填了 0」必须分开：指针区分二者，
	// 不带则用缺省值（与库列缺省同一个常量）。
	p.Concurrency = llmconfig.DefaultConcurrency
	if b.Concurrency != nil {
		p.Concurrency = *b.Concurrency
	}
	if b.APIKey == "" {
		p.KeepExistingKey = true // 编辑未重填密钥：沿用已存密文
		return p, nil
	}
	sealed, err := enc.Encrypt(b.APIKey)
	if err != nil {
		return p, fmt.Errorf("加密密钥失败: %w", err)
	}
	p.EncryptedAPIKey = sealed
	p.APIKeyLast4 = keyLast4(b.APIKey) // 与密文成对写入（脱敏辨识用）
	return p, nil
}

// validated 归一并校验入参（与落库同一口径：Normalize → Validate）。
func validated(p llmconfig.ProviderParams) (llmconfig.ProviderParams, error) {
	p.Normalize()
	return p, p.Validate()
}

// createProviderHandler 处理 POST /models/providers：新建必须带密钥；code 已存在 → 409。
func createProviderHandler(api ModelAPI, enc KeyEncrypter, peers AccountPeers, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b providerBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		if b.APIKey == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "新建 provider 必须提供 API Key"})
			return
		}
		code := strings.TrimSpace(b.Code)
		if code == "" {
			code = uuid.NewString()
		}
		params, err := b.params(code, enc)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		if params, err = validated(params); err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		p, err := api.CreateProvider(c.Request.Context(), params)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionProviderSet, "provider", p.Code, providerAuditMeta(p, keySet))
		out := gin.H{"provider": providerJSON(p)}
		putConcurrencyWarning(c.Request.Context(), out, peers, p)
		c.JSON(http.StatusOK, out)
	}
}

// updateProviderHandler 处理 PUT /models/providers/:code：只改路径指向的既有 provider
// （不存在 → 404，不借 PUT 新建）；api_key 留空 = 沿用已存密钥——已存的密钥只属于它原来那家
// 服务，地址换了主机或端口而没有重填时不给沿用（400）。
func updateProviderHandler(api ModelAPI, enc KeyEncrypter, peers AccountPeers, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		code := c.Param("code")
		var b providerBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		if b.Code != "" && b.Code != code {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体 code 与路径不一致"})
			return
		}
		params, err := b.params(code, enc)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		if params, err = validated(params); err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		if b.APIKey == "" {
			prev, err := api.ProviderByCode(c.Request.Context(), code)
			if err != nil {
				respondErr(c, http.StatusInternalServerError, err)
				return
			}
			if prev.HasKey() {
				if err := llmconfig.StoredKeyError(prev.BaseURL, params.BaseURL); err != nil {
					respondErr(c, http.StatusBadRequest, err)
					return
				}
			}
		}
		p, err := api.UpdateProvider(c.Request.Context(), params)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionProviderSet, "provider", p.Code,
			providerAuditMeta(p, keyStateOf(b.APIKey != "", false, p.HasKey())))
		out := gin.H{"provider": providerJSON(p)}
		putConcurrencyWarning(c.Request.Context(), out, peers, p)
		c.JSON(http.StatusOK, out)
	}
}

// deleteProviderHandler 处理 DELETE /models/providers/:code。
// 被模型池引用（FK ON DELETE RESTRICT）时撞约束（23503）→ 409 中文提示。
func deleteProviderHandler(api ModelAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		deleted, err := api.DeleteProvider(c.Request.Context(), c.Param("code"))
		if err != nil {
			if isForeignKeyViolation(err) {
				c.JSON(http.StatusConflict, gin.H{"error": "该 provider 仍被模型池引用，请先从池里移除再删除"})
				return
			}
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionProviderDelete, "provider", deleted.Code, providerAuditMeta(deleted, ""))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// putConcurrencyWarning 在保存后的响应里附一条提示：同一账号（服务地址与密钥都相同）的其它行
// 声明了不同的在途上限。上限按账号合并、取较小者生效，两行填得不一样时哪一行写的数都不会单独
// 生效——这值得当场说一声，而不是等限流了再来查。只提示，不改用户填的值、不失败。
func putConcurrencyWarning(ctx context.Context, out gin.H, peers AccountPeers, saved llmconfig.Provider) {
	if peers == nil {
		return
	}
	var odd []string
	for _, peer := range peers.SameAccount(ctx, saved.Code) {
		if peer.Concurrency != saved.Concurrency {
			odd = append(odd, fmt.Sprintf("%s（%d）", peer.DisplayName, peer.Concurrency))
		}
	}
	if len(odd) == 0 {
		return
	}
	out["concurrency_warning"] = fmt.Sprintf(
		"同一账号的 %s 填的账号并发上限与本行不同（本行 %d）：上限按账号合并、取其中较小者生效。"+
			"请把它们改成同一个值", strings.Join(odd, "、"), saved.Concurrency)
}

// providerJSON 是 provider 响应的单一序列化点。
// key_present：是否已设置密钥（加密落库），不含密钥值本身。
// key_last4：明文末 4 位（脱敏辨识锚点，非密钥值）。
func providerJSON(p llmconfig.Provider) gin.H {
	return gin.H{
		"code": p.Code, "type": p.Type, "base_url": p.BaseURL, "default_model": p.DefaultModel,
		"key_present": p.HasKey(), "key_last4": p.APIKeyLast4,
		"auth_scheme": p.AuthScheme, "output_limit_param": p.OutputLimitParam,
		"max_tokens": p.MaxTokens, "reasoning_effort": p.ReasoningEffort,
		"supports_tools": p.SupportsTools, "supports_vision": p.SupportsVision, "context_window": p.ContextWindow,
		"concurrency":  p.Concurrency,
		"display_name": p.DisplayName, "description": p.Description, "sort_order": p.SortOrder, "enabled": p.Enabled,
		"created_at": p.CreatedAt, "updated_at": p.UpdatedAt,
	}
}

// keyLast4 取密钥明文末 4 位（脱敏辨识用）。短于 4 位时返回全部，避免越界。
func keyLast4(plaintext string) string {
	r := []rune(plaintext)
	if len(r) <= 4 {
		return string(r)
	}
	return string(r[len(r)-4:])
}

// ── 模型池（角色 → 有序成员）──────────────────────────────────────────

// listPoolsHandler 处理 GET /models/pools：返回全部角色的模型池（含空池，界面据此渲染整张表）。
// role 的次序是词表次序（planner…assistant 在前、default 在后），成员按顺位。
func listPoolsHandler(api ModelAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		members, err := api.ListPoolMembers(c.Request.Context())
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		byRole := make(map[string][]llmconfig.PoolMember, len(members))
		for _, m := range members {
			byRole[m.Role] = append(byRole[m.Role], m)
		}
		out := make([]gin.H, 0, len(fwllm.CallRoles)+1)
		for _, role := range append(append([]fwllm.CallRole{}, fwllm.CallRoles...), fwllm.CallDefault) {
			out = append(out, poolJSON(string(role), byRole[string(role)]))
		}
		c.JSON(http.StatusOK, gin.H{"pools": out})
	}
}

// poolBody 是 PUT /models/pools/:role 的请求体：整份成员表替换该角色的池（空数组成员 = 清空，
// 与该角色落在缺省池上等价）。
type poolBody struct {
	Members []poolMemberBody `json:"members"`
}

type poolMemberBody struct {
	ProviderCode string `json:"provider_code"`
	Tier         int    `json:"tier"`
}

// savePoolHandler 处理 PUT /models/pools/:role：一个角色的池整份原子替换——顺位是同一角色内的
// 次序，逐行增删会让「谁在前」在两次写之间出现空洞，整份替换没有这个问题。
// 角色不在词表内、成员重复、顺位不是从 1 起连续 → 400；provider 不存在 → 409（外键）。
func savePoolHandler(api ModelAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		role := c.Param("role")
		var b poolBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		params := make([]llmconfig.PoolMemberParams, 0, len(b.Members))
		for _, m := range b.Members {
			code := strings.TrimSpace(m.ProviderCode)
			if code == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "provider_code 不能为空"})
				return
			}
			params = append(params, llmconfig.PoolMemberParams{Role: role, ProviderCode: code, Tier: m.Tier})
		}
		members, err := api.SetPool(c.Request.Context(), role, params)
		if err != nil {
			if isForeignKeyViolation(err) {
				c.JSON(http.StatusConflict, gin.H{"error": "provider 不存在，请先创建对应 provider"})
				return
			}
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionModelPoolSet, "model_pool", role,
			poolAuditMeta(c.Request.Context(), api, members))
		c.JSON(http.StatusOK, gin.H{"pool": poolJSON(role, members)})
	}
}

// clearPoolHandler 处理 DELETE /models/pools/:role：清空一个角色的池（此后落在缺省池上）。幂等。
// 池本来是空的时候什么都没发生，不落审计。
func clearPoolHandler(api ModelAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		role := c.Param("role")
		removed, err := api.ClearPool(c.Request.Context(), role)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		if len(removed) > 0 {
			appendOpAudit(c, aud, audit.ActionModelPoolClear, "model_pool", role,
				poolAuditMeta(c.Request.Context(), api, removed))
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// poolJSON 是一个角色模型池响应的单一序列化点。
func poolJSON(role string, members []llmconfig.PoolMember) gin.H {
	out := make([]gin.H, 0, len(members))
	for _, m := range members {
		out = append(out, gin.H{"provider_code": m.ProviderCode, "tier": m.Tier})
	}
	return gin.H{"role": role, "members": out}
}
