package tools

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/credential"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/search"
	"github.com/V3teran/liusha/internal/skill"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/toolinvocation"
	"github.com/V3teran/liusha/internal/traffic"
	"github.com/V3teran/liusha/internal/webfetch"
)

// noOpCredProvider / noOpSandbox：仅用于构造期注入（BuildTools 只存依赖不调用，
// Execute 才用）——让全部分支工具都进入注册集，供 catalog 一致性比对。
type noOpCredProvider struct{}

func (noOpCredProvider) SaveIdentities(_ context.Context, _ string, _ []credential.Identity) error {
	return nil
}
func (noOpCredProvider) GetIdentitiesByHost(_ context.Context, _ string) ([]credential.Identity, error) {
	return nil, nil
}
func (noOpCredProvider) DeleteIdentity(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}
func (noOpCredProvider) ListHosts(_ context.Context) ([]credential.HostSummary, error) {
	return nil, nil
}

type noOpSandbox struct{}

func (noOpSandbox) Exec(_ context.Context, _ sandbox.ExecRequest) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}

type noOpSearcher struct{}

func (noOpSearcher) Search(context.Context, string, int) (search.Page, error) {
	return search.Page{}, nil
}
func (noOpSearcher) Budget() time.Duration { return time.Second }

type noOpWebFetch struct{}

func (noOpWebFetch) Fetch(context.Context, string) (webfetch.Page, error) {
	return webfetch.Page{}, nil
}

type noOpInvocations struct{}

func (noOpInvocations) Read(context.Context, toolinvocation.Scope, int64, int, int) (toolinvocation.OutputSlice, error) {
	return toolinvocation.OutputSlice{}, nil
}
func (noOpInvocations) Search(context.Context, toolinvocation.Scope, int64, string, int, int) (toolinvocation.OutputSearch, error) {
	return toolinvocation.OutputSearch{}, nil
}
func (noOpInvocations) List(context.Context, toolinvocation.Scope, toolinvocation.ListFilter, int) ([]toolinvocation.Summary, error) {
	return nil, nil
}

// TestFunctionToolCatalogSync 防漂移：registry.FunctionToolCatalog（前端工具目录
// 事实源，经 toolstore.Reconcile 入库）与 BuildTools 实际构造集严格双向一致。
// evaluator 包本地注册的 repro_replay 以白名单追加比对。
func TestFunctionToolCatalogSync(t *testing.T) {
	// 一个最小 skill 视图，让 skill_read 进入注册集（空视图不注册）。
	skillSet := &singleCardReader{card: &skill.Card{Key: "probe", Name: "probe", Description: "p", Body: "正文"}}

	deps := Deps{
		Tasks:                  &task.Store{},
		Corpus:                 &corpus.Service{},
		ProxyStore:             &traffic.ProxyStore{},
		AgentStore:             &traffic.AgentStore{},
		Creds:                  noOpCredProvider{},
		WebSearch:              noOpSearcher{},
		CodeSearch:             noOpSearcher{},
		WebFetch:               noOpWebFetch{},
		Invocations:            noOpInvocations{},
		Sandbox:                noOpSandbox{},
		Egress:                 http.DefaultClient,
		StepToolTimeoutSeconds: 1800,
		OutputWindowBytes:      65536,
		Skills:                 skillSet,
	}

	registered := make(map[string]bool)
	var built []string
	for _, tl := range BuildTools(deps, []string{"*"}) { // "*" = 全量（nil 现语义为默认拒绝）
		registered[tl.Name()] = true
		built = append(built, tl.Name())
	}
	// 审批规则能写的工具就是本包构造的全部工具（执行者与评估者调用的都经审批的门）
	var gated []string
	for _, s := range OperationCatalog() {
		gated = append(gated, s.Tool)
	}
	if !assert.ElementsMatch(t, built, gated, "审批规则的工具目录与 BuildTools 构造集一致") {
		return
	}
	registered["repro_replay"] = true // evaluator judge 本地注册
	// planner/monitor 包内本地注册的图工具（不经 tools.BuildTools）
	registered["graph_read"] = true
	registered["progress_evaluate"] = true
	registered["task_survey"] = true
	registered["decision_publish"] = true
	registered["group_say"] = true // coordinator 为工作群装配（internal/discussion）
	registered["group_ask"] = true

	inCatalog := make(map[string]bool)
	for _, meta := range registry.FunctionToolCatalog {
		if inCatalog[meta.Name] {
			t.Errorf("catalog 重复项: %s", meta.Name)
		}
		inCatalog[meta.Name] = true
		if !registered[meta.Name] {
			t.Errorf("catalog 声明了未注册的工具（漂移）: %s", meta.Name)
		}
	}
	for name := range registered {
		if !inCatalog[name] {
			t.Errorf("已注册工具不在 catalog（漏登记）: %s", name)
		}
	}
}

// singleCardReader 是 skill.Reader 的最小替身：单张卡片的内存视图。
type singleCardReader struct {
	card *skill.Card
}

func (r *singleCardReader) Metas(context.Context) ([]*skill.Card, error) {
	return []*skill.Card{r.card}, nil
}

func (r *singleCardReader) Load(_ context.Context, name string) (*skill.Card, error) {
	if name == r.card.Key {
		return r.card, nil
	}
	return nil, fmt.Errorf("skill %q 不存在", name)
}
