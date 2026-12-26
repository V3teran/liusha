//go:build integration

package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// fullDeps 给每个可选依赖装上桩：路由组因此全部注册，元测试得以遍历完整路由清单。
// 桩的方法体是 panic——元测试只走认证中间件（401 在处理器之前短路），桩永远不该被调到。
func fullDeps() Deps {
	return Deps{
		Auth:                  newFakeAuthStore(),
		AuthAudit:             stubAuthAudit{},
		OpAudit:               stubOpAudit{},
		CredentialAudit:       stubCredentialAudit{},
		TaskStatus:            stubTaskStatusResolver{},
		Credentials:           stubCredentialsAPI{},
		Findings:              stubFindingsAPI{},
		Workspaces:            emptyWorkspace{},
		WorkspaceLabels:       stubWorkspaceLabelsAPI{},
		ModelCalls:            stubModelCallsAPI{},
		ConversationStarter:   stubConversationStarter{},
		Conversations:         stubConversationsAPI{},
		Workgroups:            stubWorkgroupAPI{},
		ConversationPublisher: stubConversationPublisher{},
		EventStream:           stubEventStream{},
		FollowUp:              stubFollowUpAPI{},
		WorkItems:             stubWorkItemResolver{},
		TaskControl:           stubTaskControlAPI{},
		TaskSteering:          stubTaskSteeringAPI{},
		LiveRuns:              stubLiveRunReader{},
		Deleter:               stubConversationDeleter{},
		Attachments:           stubAttachmentUploader{},
		AttachmentContext:     stubAttachmentContext{},
		AttachmentMaxBytes:    1 << 20,
		Renamer:               stubConversationRenamer{},
		AssistantModels:       stubAssistantModelAPI{},
		ConfigStore:           stubConfigAPI{},
		Traffic:               stubTrafficAPI{},
		ToolCatalog:           stubToolCatalogAPI{},
		SandboxInventory:      stubSandboxInventoryAPI{},
		SearchServices:        stubSearchServicesAPI{},
		KeyDecrypter:          stubKeyDecrypter{},
		Models:                stubModelAPI{},
		KeyEncrypter:          stubKeyEncrypter{},
		AccountPeers:          stubAccountPeers{},
		ProviderProber:        stubProviderProber{},
		RetrievalDiagnoser:    stubRetrievalDiagnoser{},
		RetrievalModelIndex:   stubRetrievalModelIndex{},
		Settings:              stubSettingsAPI{},
		UsageLLM:              stubLLMUsageAggregator{},
		UsageTools:            stubToolUsageAggregator{},
		SkillStore:            stubSkillAPI{},
		ScenarioStore:         stubScenarioAPI{},
		Constraints:           stubConstraintsAPI{},
		ApprovalRules:         stubApprovalRulesAPI{},
		Approvals:             stubApprovalsAPI{},
		Governance:            stubGovernanceAPI{},
		Corpus:                stubCorpusAPI{},
		RetrievalHealth:       stubRetrievalHealthReader{},
		ExplorationGraph:      stubExplorationGraphAPI{},
		TaskReader:            stubTaskReader{},
		Tasks:                 stubTasksAPI{},
		TaskDispatch:          stubTaskDispatchAPI{},
		Schedules:             stubSchedulesAPI{},
		AuditReader:           stubAuditReader{},
		Logs:                  stubLogsAPI{},
		Overview:              stubOverviewAPI{},
		Runners:               stubRunnerRegistryAPI{},
		ProxyTraffic:          stubProxyTrafficAPI{},
		DataStores:            stubDataStoresAPI{},
		Proxy:                 stubProxyStatusAPI{},
	}
}

// 认证白名单之外的每个 /api 路由，无会话一律 401（fail-closed 的清单级核对：以后新增路由
// 忘了挂进认证，这条元测试直接红）。白名单只有登录与登出——登录要能进（否则没人能拿到
// 会话），登出要能进（清掉过期会话的 Cookie 不被 401 挡住）。
func TestAllAPIRoutesRequireAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := NewServer(fullDeps()).(*gin.Engine)

	whitelist := map[string]bool{
		"/api/auth/login":  true,
		"/api/auth/logout": true,
	}
	checked := 0
	for _, route := range engine.Routes() {
		if !strings.HasPrefix(route.Path, "/api") {
			continue
		}
		path := paramPattern.ReplaceAllString(route.Path, "x")
		srv := httptest.NewServer(engine)
		req, err := http.NewRequest(route.Method, srv.URL+path, nil)
		if err != nil {
			t.Fatalf("build request %s %s: %v", route.Method, route.Path, err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do %s %s: %v", route.Method, route.Path, err)
		}
		_ = resp.Body.Close()
		srv.Close()
		if whitelist[route.Path] {
			if resp.StatusCode == http.StatusUnauthorized {
				t.Errorf("白名单路由 %s %s 不应 401（没人能登录了）", route.Method, route.Path)
			}
			continue
		}
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("无会话访问 %s %s 应 401，得 %d", route.Method, route.Path, resp.StatusCode)
		}
		checked++
	}
	if checked < 40 {
		t.Fatalf("应核对到全部 /api 路由（全依赖装配下应远超 40 条），只核到 %d", checked)
	}
}

var paramPattern = regexp.MustCompile(`:[^/]+`)

// auditOutlet 判定一行注册代码是否挂了审计出口。
func auditOutlet(line string) bool {
	return strings.Contains(line, "d.OpAudit") ||
		strings.Contains(line, "d.AuthAudit") ||
		strings.Contains(line, "d.CredentialAudit")
}

// writeRouteExemptions 是「写操作必须落操作审计」的豁免清单（手册「操作审计」一节的口径，
// 每条带理由）。静态元测试据此核对：注册行没挂审计出口的写路由，必须出现在这里。
func writeRouteExemptions() map[string]string {
	return map[string]string{
		"POST /conversations":                        "对话本身就是记录；建任务（含从会话升级）的审计由分发服务落（auditTask）",
		"POST /conversations/:id/messages":           "对话里的消息不落；要执行的消息成为要求时由分发服务落 task.goal_append",
		"POST /attachments":                          "对话里的附件不落（附件在会话里）",
		"POST /conversations/:id/attachments":        "对话里的附件不落（附件在会话里）",
		"PATCH /conversations/:id":                   "对话改名不落（对话本身就是记录）",
		"POST /conversations/:id/discussions":        "公开讨论是对话记录，不落",
		"DELETE /conversations/:id/discussions/:seq": "撤回讨论是对话记录的变更，不落",
		"POST /models/providers/diagnose":            "实测接口（不落库）",
		"POST /models/providers/models":              "实测接口（不落库）",
		"POST /models/retrieval/diagnose":            "实测接口（不落库）",
		"POST /search-services/diagnose":             "实测接口（不落库）",
		"POST /corpus/search":                        "只读（POST 载体）",
		"POST /corpus":                               "corpusHandlers 构造行注入 d.OpAudit，处理器内部落（corpus.set）",
		"POST /corpus/import":                        "corpusHandlers 构造行注入 d.OpAudit，处理器内部落（corpus.import）",
		"PATCH /corpus/:id":                          "corpusHandlers 构造行注入 d.OpAudit，处理器内部落（corpus.set）",
		"DELETE /corpus/:id":                         "corpusHandlers 构造行注入 d.OpAudit，处理器内部落（corpus.delete）",
		"PUT /conversations/:id/announcement":        "changeAnnouncementHandler 构造行注入 d.OpAudit（公告的发布/更新/删除同一处理器，settings.set）",
		"DELETE /conversations/:id/announcement":     "changeAnnouncementHandler 构造行注入 d.OpAudit（公告的发布/更新/删除同一处理器，settings.set）",
	}
}

// constructorChecks 是豁免依据的核对针：处理器构造行必须真的注入了审计出口，
// 构造改了对应豁免就失效（元测试会红）。
var constructorChecks = map[string]string{
	"corpusHandlers":            "aud: d.OpAudit",
	"changeAnnouncementHandler": "d.OpAudit",
}

// constructorForExemption 从豁免理由里取出要核对的处理器构造名。
func constructorForExemption(reason string) string {
	for _, name := range []string{"corpusHandlers", "changeAnnouncementHandler"} {
		if strings.Contains(reason, name) {
			return name
		}
	}
	return ""
}

// TestWriteRoutesDeclareAudit：手册「控制台里每一个会改动东西的接口都落审计」的清单级核对——
// 扫描全部路由注册行，写方法（POST/PUT/PATCH/DELETE）要么行内挂了审计出口，要么在带理由的
// 豁免清单里。新增写接口忘了落审计，这条元测试直接红。
func TestWriteRoutesDeclareAudit(t *testing.T) {
	sources := []string{"route_groups.go", "discussion_handler.go", "corpus_handler.go"}
	routeLine := regexp.MustCompile(`^\s*r\.(GET|POST|PUT|PATCH|DELETE)\("([^"]+)"`)
	checked := 0
	for _, name := range sources {
		b, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatalf("读源码 %s: %v", name, err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			m := routeLine.FindStringSubmatch(line)
			if m == nil || m[1] == "GET" {
				continue
			}
			key := m[1] + " " + m[2]
			if reason, ok := writeRouteExemptions()[key]; ok {
				// 豁免依据是「构造行真的注入了审计出口」的，核到它——构造改了这条豁免就失效。
				if constructor := constructorForExemption(reason); constructor != "" {
					found := false
					for _, name := range sources {
						b2, err := os.ReadFile(filepath.Join(".", name))
						if err == nil && strings.Contains(string(b2), constructorChecks[constructor]) {
							found = true
							break
						}
					}
					if !found {
						t.Errorf("%s 的豁免依据（%s 构造注入 d.OpAudit）已不存在，请改豁免或补行内审计", key, constructor)
					}
				}
				checked++
				continue
			}
			if !auditOutlet(line) {
				t.Errorf("写路由 %s %s（%s:%d）既没挂审计出口也不在豁免清单：手册口径每个改动接口都要落审计",
					m[1], m[2], name, i+1)
			}
			checked++
		}
	}
	if checked < 30 {
		t.Fatalf("应核对到全部写路由（应远超 30 条），只核到 %d", checked)
	}
}
