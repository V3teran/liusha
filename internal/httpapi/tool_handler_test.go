package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/override"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/search"
	"github.com/V3teran/liusha/internal/toolstore"
)

// fakeConfig 是 ConfigAPI 的内存桩：改动真的落到智能体上（生效值变了，调用方才比得出改了什么），
// 同时记下最近一次写入的参数。出厂配置在 defaults 里；没给出厂配置的智能体恢复出厂时什么都不变。
// 名单字段的「全部减一项」表达不了：名单是 * 时取消某一项按不变处理。
type fakeConfig struct {
	agents   []agent.Agent
	defaults map[string]agent.Config

	toggled struct {
		code, field, elem string
		on                bool
	}
	patched     override.Document
	resetFields []string
	patchErr    error
}

func (f *fakeConfig) Agents(context.Context) ([]agent.Agent, error) { return f.agents, nil }

func (f *fakeConfig) AgentDetails(context.Context) ([]configstore.AgentDetail, error) {
	out := make([]configstore.AgentDetail, 0, len(f.agents))
	for _, a := range f.agents {
		out = append(out, configstore.AgentDetail{Agent: a, Overrides: map[string]override.State{}})
	}
	return out, nil
}

func (f *fakeConfig) AgentDetail(ctx context.Context, code string) (configstore.AgentDetail, error) {
	all, _ := f.AgentDetails(ctx)
	for _, d := range all {
		if d.Agent.Code == code {
			return d, nil
		}
	}
	return configstore.AgentDetail{}, fmt.Errorf("agent %q %w", code, configstore.ErrNotFound)
}

func (f *fakeConfig) PatchAgent(_ context.Context, code string, changes override.Document) (agent.Agent, error) {
	f.patched = changes
	if f.patchErr != nil {
		return agent.Agent{}, f.patchErr
	}
	for i := range f.agents {
		if f.agents[i].Code != code {
			continue
		}
		if err := applyAgent(&f.agents[i], changes); err != nil {
			return agent.Agent{}, err
		}
		return f.agents[i], nil
	}
	return agent.Agent{}, fmt.Errorf("agent %q %w", code, configstore.ErrNotFound)
}

func (f *fakeConfig) SetAgentMembership(_ context.Context, code, field, elem string, on bool) (agent.Agent, error) {
	f.toggled.code, f.toggled.field, f.toggled.elem, f.toggled.on = code, field, elem, on
	var setChange struct {
		On, Off []string
	}
	if on {
		setChange.On = []string{elem}
	} else {
		setChange.Off = []string{elem}
	}
	raw, _ := json.Marshal(setChange)
	for i := range f.agents {
		if f.agents[i].Code != code {
			continue
		}
		if err := applyAgent(&f.agents[i], override.Document{field: raw}); err != nil {
			return agent.Agent{}, err
		}
		return f.agents[i], nil
	}
	return agent.Agent{}, fmt.Errorf("agent %q %w", code, configstore.ErrNotFound)
}

func (f *fakeConfig) ResetAgent(_ context.Context, code string, fields ...string) (agent.Agent, error) {
	f.resetFields = fields
	back := override.Document{}
	if def, ok := f.defaults[code]; ok {
		defDoc, err := override.ToDocument(def)
		if err != nil {
			return agent.Agent{}, err
		}
		if len(fields) == 0 {
			back = defDoc
		} else {
			for _, name := range fields {
				back[name] = defDoc[name]
			}
		}
	}
	for i := range f.agents {
		if f.agents[i].Code != code {
			continue
		}
		if err := applyAgent(&f.agents[i], back); err != nil {
			return agent.Agent{}, err
		}
		return f.agents[i], nil
	}
	return agent.Agent{}, fmt.Errorf("agent %q %w", code, configstore.ErrNotFound)
}

// fieldRef 取一个配置字段的地址：整值字段是它自己的地址，名单字段是名单的地址；认不出的字段
// 返回 nil。
func agentFieldRef(a *agent.Agent, name string) any {
	c := &a.Config
	switch name {
	case agent.FieldCharter:
		return &c.Charter
	case agent.FieldDescription:
		return &c.Description
	case agent.FieldFunctionTools:
		return &c.FunctionTools
	case agent.FieldCliTools:
		return &c.CliTools
	case agent.FieldSkills:
		return &c.Skills
	case agent.FieldMaxIterations:
		return &c.MaxIterations
	}
	return nil
}

// apply 把一次修改落到一个智能体上：整值字段直接换，名单字段接受新名单或 {on, off} 增减；认不出
// 的字段忽略（字段合不合法由真正的存储校验）。
func applyAgent(a *agent.Agent, changes override.Document) error {
	for name, raw := range changes {
		ref := agentFieldRef(a, name)
		if ref == nil {
			continue
		}
		if list, ok := ref.(*[]string); ok {
			var (
				next []string
				diff struct{ On, Off []string }
			)
			if json.Unmarshal(raw, &next) == nil {
				*list = next
				continue
			}
			if err := json.Unmarshal(raw, &diff); err != nil {
				return fmt.Errorf("%w: %w", override.ErrInvalid, err)
			}
			for _, e := range diff.On {
				if !slices.Contains(*list, e) && !slices.Contains(*list, "*") {
					*list = append(*list, e)
				}
			}
			for _, e := range diff.Off {
				if slices.Contains(*list, e) {
					*list = slices.DeleteFunc(slices.Clone(*list), func(x string) bool { return x == e })
				}
			}
			continue
		}
		if err := json.Unmarshal(raw, ref); err != nil {
			return fmt.Errorf("%w: %w", override.ErrInvalid, err)
		}
	}
	return nil
}

type fakeToolCatalog struct{ tools []toolstore.Definition }

func (f fakeToolCatalog) List(context.Context, toolstore.ListParams) ([]toolstore.Definition, error) {
	return f.tools, nil
}
func (f fakeToolCatalog) Count(context.Context, toolstore.ListParams) (int, error) {
	return len(f.tools), nil
}
func (f fakeToolCatalog) Get(_ context.Context, name string) (toolstore.Definition, error) {
	for _, t := range f.tools {
		if t.Name == name {
			return t, nil
		}
	}
	return toolstore.Definition{}, fmt.Errorf("get tool %q: %w", name, pgx.ErrNoRows) // 与真实 store 同口径
}

// brokenToolCatalog 的读取一律失败（存储故障）。
type brokenToolCatalog struct{ fakeToolCatalog }

func (brokenToolCatalog) Get(context.Context, string) (toolstore.Definition, error) {
	return toolstore.Definition{}, errors.New("connection refused")
}

// 读工具失败不是「工具不存在」：存储故障报 5xx（并记日志），不让调用方以为工具被删了。
func TestToolHandlers_StorageFailureIs5xx(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	cfg := &fakeConfig{agents: twoAgents()}
	r.GET("/tools/:name", getToolHandler(brokenToolCatalog{}, cfg, nil, nil))
	r.PUT("/tools/:name/agents/:code", assignToolHandler(brokenToolCatalog{}, cfg, nil))
	if w := serve(r, http.MethodGet, "/tools/nmap", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("读取失败应 500，得 %d", w.Code)
	}
	if w := serve(r, http.MethodPut, "/tools/nmap/agents/executor", `{"involved":true}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("读取失败应 500，得 %d", w.Code)
	}
}

func twoAgents() []agent.Agent {
	return []agent.Agent{
		{Code: "executor", Name: "执行者", Config: agent.Config{CliTools: []string{"*"}, FunctionTools: []string{"http_request"}}},
		{Code: "planner", Name: "规划者", Config: agent.Config{CliTools: []string{}, FunctionTools: []string{"graph_read"}}},
	}
}

// fakeInventory 是 SandboxInventoryAPI 的桩；err 非 nil 模拟沙盒不可达。
type fakeInventory struct {
	inv sandbox.Inventory
	err error
}

func (f fakeInventory) Inventory(context.Context) (sandbox.Inventory, error) { return f.inv, f.err }

func toolRouterWith(cfg *fakeConfig, inv SandboxInventoryAPI, ss SearchServicesAPI) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	tools := fakeToolCatalog{tools: []toolstore.Definition{
		{Name: "nmap", Kind: toolstore.KindCLI},
		{Name: "sqlmap", Kind: toolstore.KindCLI},
		{Name: "http_request", Kind: toolstore.KindFunction},
		{Name: "browser_drive", Kind: toolstore.KindFunction},
		{Name: "web_search", Kind: toolstore.KindFunction},
		{Name: "code_search", Kind: toolstore.KindFunction},
		{Name: "web_fetch", Kind: toolstore.KindFunction},
	}}
	r.GET("/tools", listToolsHandler(tools, inv, ss))
	r.GET("/tools/:name", getToolHandler(tools, cfg, inv, ss))
	r.PUT("/tools/:name/agents/:code", assignToolHandler(tools, cfg, nil))
	return r
}

func toolRouter(cfg *fakeConfig) *gin.Engine { return toolRouterWith(cfg, nil, nil) }

func toolAvailability(t *testing.T, r *gin.Engine) map[string]*string {
	t.Helper()
	body := serve(r, http.MethodGet, "/tools", "").Body.String()
	var resp struct {
		Tools []struct {
			Name         string  `json:"name"`
			Availability *string `json:"availability"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatal(err)
	}
	out := map[string]*string{}
	for _, tool := range resp.Tools {
		out[tool.Name] = tool.Availability
	}
	return out
}

// 可用性：CLI 工具按沙盒上报，browser_drive 按浏览器能力，检索工具按有没有接入检索对应对象的
// 服务，其余函数工具恒可用；判定依赖读不到时为 null（未知），不误报不可用。发请求的工具的
// 连接从沙盒出去，沙盒不可达时它的可用性与浏览器一样未知。
func TestListTools_Availability(t *testing.T) {
	inv := fakeInventory{inv: sandbox.Inventory{Tools: map[string]bool{"nmap": true, "sqlmap": false}}}
	got := toolAvailability(t, toolRouterWith(&fakeConfig{}, inv, &fakeSearchServices{}))
	want := map[string]string{"nmap": "available", "sqlmap": "not_installed", "http_request": "available",
		"browser_drive": "not_installed", "web_search": "not_connected", "code_search": "not_connected",
		"web_fetch": "available"}
	for name, w := range want {
		if got[name] == nil || *got[name] != w {
			t.Errorf("%s availability=%v，期望 %s", name, got[name], w)
		}
	}

	// 只接入了网页检索：web_search 可用，code_search 仍未接入
	web := &fakeSearchServices{recs: []search.Record{{ID: "a", Protocol: search.ProtocolSogou, Enabled: true}}}
	got = toolAvailability(t, toolRouterWith(&fakeConfig{}, inv, web))
	if a := got["web_search"]; a == nil || *a != "available" {
		t.Errorf("接入了网页检索后 web_search 应可用，得 %v", a)
	}
	if a := got["code_search"]; a == nil || *a != "not_connected" {
		t.Errorf("没接入代码检索时 code_search 应未接入，得 %v", a)
	}

	// 沙盒不可达：依赖沙盒的未知，不依赖的照常判定
	down := fakeInventory{err: errors.New("connection refused")}
	got = toolAvailability(t, toolRouterWith(&fakeConfig{}, down, nil))
	if got["nmap"] != nil || got["browser_drive"] != nil || got["web_search"] != nil || got["code_search"] != nil ||
		got["http_request"] != nil {
		t.Errorf("依赖读不到的应为 null：%v %v %v %v %v", got["nmap"], got["browser_drive"], got["web_search"],
			got["code_search"], got["http_request"])
	}
	if got["web_fetch"] == nil || *got["web_fetch"] != "available" {
		t.Errorf("不依赖沙盒的函数工具照常可用，得 %v", got["web_fetch"])
	}
	w := serve(toolRouterWith(&fakeConfig{agents: twoAgents()}, down, nil), http.MethodGet, "/tools/nmap", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"availability":null`) {
		t.Fatalf("详情同样给 null: %d %s", w.Code, w.Body.String())
	}
}

// 文本筛选参数叫 search（与其它列表接口同名），原样交给工具目录去筛。
func TestListTools_Search(t *testing.T) {
	rec := &recordingToolCatalog{fakeToolCatalog: fakeToolCatalog{tools: []toolstore.Definition{{Name: "nmap", Kind: toolstore.KindCLI}}}}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	registerToolCatalogRoutes(r, Deps{ToolCatalog: rec, ConfigStore: &fakeConfig{}})
	if w := serve(r, http.MethodGet, "/tools?search=nmap", ""); w.Code != http.StatusOK {
		t.Fatalf("状态码 %d，期望 200", w.Code)
	}
	if rec.got.Search != "nmap" {
		t.Errorf("目录收到的文本筛选 = %q，期望 nmap", rec.got.Search)
	}
}

// recordingToolCatalog 记下列表收到的入参（筛选在目录层做，这里不筛）。
type recordingToolCatalog struct {
	fakeToolCatalog
	got toolstore.ListParams
}

func (f *recordingToolCatalog) List(_ context.Context, p toolstore.ListParams) ([]toolstore.Definition, error) {
	f.got = p
	return f.tools, nil
}

// 装配态按生效名单判断，"*" 即全部。
func TestGetTool_InvolvedFollowsEffectiveList(t *testing.T) {
	r := toolRouter(&fakeConfig{agents: twoAgents()})
	w := serve(r, http.MethodGet, "/tools/nmap", "")
	if w.Code != http.StatusOK {
		t.Fatalf("得 %d", w.Code)
	}
	body := w.Body.String()
	if want := `{"code":"executor","involved":true,"name":"执行者"}`; !strings.Contains(body, want) {
		t.Fatalf("executor 名单为 * 应 involved: %s", body)
	}
	if want := `{"code":"planner","involved":false,"name":"规划者"}`; !strings.Contains(body, want) {
		t.Fatalf("planner 未装配 nmap: %s", body)
	}
}

// 装卸记为对应名单字段的单项勾选或取消。
func TestAssignTool_TogglesFieldByKind(t *testing.T) {
	cfg := &fakeConfig{agents: twoAgents()}
	r := toolRouter(cfg)
	if w := serve(r, http.MethodPut, "/tools/nmap/agents/executor", `{"involved":false}`); w.Code != http.StatusOK {
		t.Fatalf("得 %d (%s)", w.Code, w.Body.String())
	}
	if cfg.toggled.field != agent.FieldCliTools || cfg.toggled.elem != "nmap" || cfg.toggled.on {
		t.Fatalf("CLI 工具应取消 cli_tools 名单项: %+v", cfg.toggled)
	}
	if w := serve(r, http.MethodPut, "/tools/http_request/agents/planner", `{"involved":true}`); w.Code != http.StatusOK {
		t.Fatalf("得 %d", w.Code)
	}
	if cfg.toggled.field != agent.FieldFunctionTools || !cfg.toggled.on {
		t.Fatalf("函数工具应勾选 function_tools 名单项: %+v", cfg.toggled)
	}
}

// involved 必填：缺字段若按 false 处理会把格式错误的请求静默执行成「卸载」。
func TestAssignTool_InvolvedRequired(t *testing.T) {
	cfg := &fakeConfig{agents: twoAgents()}
	r := toolRouter(cfg)
	if w := serve(r, http.MethodPut, "/tools/nmap/agents/executor", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("缺 involved 应 400，得 %d", w.Code)
	}
	if cfg.toggled.code != "" {
		t.Fatal("非法请求不应触达 store")
	}
	if w := serve(r, http.MethodPut, "/tools/nope/agents/executor", `{"involved":true}`); w.Code != http.StatusNotFound {
		t.Fatalf("工具不存在应 404，得 %d", w.Code)
	}
}
