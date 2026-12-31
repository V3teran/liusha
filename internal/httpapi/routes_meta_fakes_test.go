//go:build integration

package httpapi

// 本文件由接口清单机械生成：每个 Deps 窄接口一个 panic 桩。元测试只走认证中间件
// （401 在处理器之前短路），桩的方法体永远不该被执行——执行了就是路由装配错了。

import (
	"context"
	"io"
	"time"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/credential"
	"github.com/V3teran/liusha/internal/cronschedule"
	"github.com/V3teran/liusha/internal/db"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/finding"
	"github.com/V3teran/liusha/internal/framework/workgroup"
	"github.com/V3teran/liusha/internal/llmconfig"
	"github.com/V3teran/liusha/internal/llminvocation"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/override"
	"github.com/V3teran/liusha/internal/overview"
	"github.com/V3teran/liusha/internal/proxystatus"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/retrievalstatus"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/scenariostore"
	"github.com/V3teran/liusha/internal/search"
	"github.com/V3teran/liusha/internal/settingstore"
	"github.com/V3teran/liusha/internal/skillstore"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/toolinvocation"
	"github.com/V3teran/liusha/internal/toolstore"
	"github.com/V3teran/liusha/internal/traffic"
	"github.com/V3teran/liusha/internal/worker"
)

type stubAccountPeers struct{}

func (stubAccountPeers) SameAccount(ctx context.Context, code string) []llmconfig.Provider {
	panic("meta 桩不该被调到: AccountPeers")
}

type stubApprovalRulesAPI struct{}

func (stubApprovalRulesAPI) ApprovalRules(ctx context.Context) ([]approval.Rule, error) {
	panic("meta 桩不该被调到: ApprovalRulesAPI")
}

func (stubApprovalRulesAPI) OperationCatalog() []registry.OperationSpec {
	panic("meta 桩不该被调到: ApprovalRulesAPI")
}

func (stubApprovalRulesAPI) CreateApprovalRule(ctx context.Context, d approval.RuleDraft) (approval.Rule, error) {
	panic("meta 桩不该被调到: ApprovalRulesAPI")
}

func (stubApprovalRulesAPI) UpdateApprovalRule(ctx context.Context, id string, d approval.RuleDraft) (approval.Rule, error) {
	panic("meta 桩不该被调到: ApprovalRulesAPI")
}

func (stubApprovalRulesAPI) DeleteApprovalRule(ctx context.Context, id string) (approval.Rule, error) {
	panic("meta 桩不该被调到: ApprovalRulesAPI")
}

func (stubApprovalRulesAPI) RestoreApprovalRule(ctx context.Context, id string) (approval.Rule, error) {
	panic("meta 桩不该被调到: ApprovalRulesAPI")
}

func (stubApprovalRulesAPI) SetApprovalRulesEnabled(ctx context.Context, ids []string, enabled bool) ([]approval.Rule, error) {
	panic("meta 桩不该被调到: ApprovalRulesAPI")
}

func (stubApprovalRulesAPI) DeleteApprovalRules(ctx context.Context, ids []string) ([]approval.Rule, error) {
	panic("meta 桩不该被调到: ApprovalRulesAPI")
}

type stubApprovalsAPI struct{}

func (stubApprovalsAPI) List(ctx context.Context, f approval.Filter) ([]approval.Item, int, error) {
	panic("meta 桩不该被调到: ApprovalsAPI")
}

func (stubApprovalsAPI) Get(ctx context.Context, id string) (approval.Item, error) {
	panic("meta 桩不该被调到: ApprovalsAPI")
}

func (stubApprovalsAPI) CountPending(ctx context.Context) (int, error) {
	panic("meta 桩不该被调到: ApprovalsAPI")
}

type stubAssistantModelAPI struct{}

func (stubAssistantModelAPI) AssistantModelOptions(ctx context.Context) (conversation.AssistantModelOptions, error) {
	panic("meta 桩不该被调到: AssistantModelAPI")
}

func (stubAssistantModelAPI) SetAssistantModel(ctx context.Context, conversationID string, choice conversation.AssistantChoice) (conversation.AssistantChoice, conversation.AssistantChoiceChange, error) {
	panic("meta 桩不该被调到: AssistantModelAPI")
}

type stubAttachmentContext struct{}

func (stubAttachmentContext) GetConversation(ctx context.Context, id string) (conversation.Conversation, error) {
	panic("meta 桩不该被调到: AttachmentContext")
}

func (stubAttachmentContext) GetByID(ctx context.Context, id string) (task.Task, error) {
	panic("meta 桩不该被调到: AttachmentContext")
}

type stubAttachmentUploader struct{}

func (stubAttachmentUploader) SaveUpload(ctx context.Context, dest attachment.Dest, r io.ReadSeeker, filename string, sizeCap int64) (attachment.Ref, error) {
	panic("meta 桩不该被调到: AttachmentUploader")
}

func (stubAttachmentUploader) SweepStalePending(maxAge time.Duration) {
	panic("meta 桩不该被调到: AttachmentUploader")
}

type stubAuditReader struct{}

func (stubAuditReader) List(ctx context.Context, f audit.Filter) (audit.Page, error) {
	panic("meta 桩不该被调到: AuditReader")
}

type stubAuthAudit struct{}

func (stubAuthAudit) Append(ctx context.Context, e audit.Event) (int64, error) {
	panic("meta 桩不该被调到: AuthAudit")
}

type stubConfigAPI struct{}

func (stubConfigAPI) Agents(ctx context.Context) ([]agent.Agent, error) {
	panic("meta 桩不该被调到: ConfigAPI")
}

func (stubConfigAPI) AgentDetails(ctx context.Context) ([]configstore.AgentDetail, error) {
	panic("meta 桩不该被调到: ConfigAPI")
}

func (stubConfigAPI) AgentDetail(ctx context.Context, code string) (configstore.AgentDetail, error) {
	panic("meta 桩不该被调到: ConfigAPI")
}

func (stubConfigAPI) PatchAgent(ctx context.Context, code string, changes override.Document) (agent.Agent, error) {
	panic("meta 桩不该被调到: ConfigAPI")
}

func (stubConfigAPI) SetAgentMembership(ctx context.Context, code, field, elem string, on bool) (agent.Agent, error) {
	panic("meta 桩不该被调到: ConfigAPI")
}

func (stubConfigAPI) ResetAgent(ctx context.Context, code string, fields ...string) (agent.Agent, error) {
	panic("meta 桩不该被调到: ConfigAPI")
}

type stubConstraintsAPI struct{}

func (stubConstraintsAPI) StandingConstraints(ctx context.Context) ([]constraint.Standing, error) {
	panic("meta 桩不该被调到: ConstraintsAPI")
}

func (stubConstraintsAPI) CreateStandingConstraint(ctx context.Context, body string, enabled bool) (constraint.Standing, error) {
	panic("meta 桩不该被调到: ConstraintsAPI")
}

func (stubConstraintsAPI) UpdateStandingConstraint(ctx context.Context, id, body string, enabled bool) (constraint.Standing, error) {
	panic("meta 桩不该被调到: ConstraintsAPI")
}

func (stubConstraintsAPI) DeleteStandingConstraint(ctx context.Context, id string) (constraint.Standing, error) {
	panic("meta 桩不该被调到: ConstraintsAPI")
}

type stubConversationDeleter struct{}

func (stubConversationDeleter) DeleteConversation(ctx context.Context, id string) (conversation.Conversation, error) {
	panic("meta 桩不该被调到: ConversationDeleter")
}

type stubConversationPublisher struct{}

func (stubConversationPublisher) PublishMessage(ctx context.Context, conversationID string, msg any) error {
	panic("meta 桩不该被调到: ConversationPublisher")
}

type stubConversationRenamer struct{}

func (stubConversationRenamer) SetTitle(ctx context.Context, id, title string) error {
	panic("meta 桩不该被调到: ConversationRenamer")
}

type stubConversationStarter struct{}

func (stubConversationStarter) StartConversation(ctx context.Context, brief string, attachments []attachment.Ref, scenario *string, askOnly bool, refs []string, assistant conversation.AssistantChoice) (conversationID, taskID string, err error) {
	panic("meta 桩不该被调到: ConversationStarter")
}

type stubConversationsAPI struct{}

func (stubConversationsAPI) ListConversations(ctx context.Context, f conversation.ListFilter) ([]conversation.Conversation, bool, error) {
	panic("meta 桩不该被调到: ConversationsAPI")
}

func (stubConversationsAPI) CountConversations(ctx context.Context, f conversation.ListFilter) (int, error) {
	panic("meta 桩不该被调到: ConversationsAPI")
}

func (stubConversationsAPI) GetConversation(ctx context.Context, id string) (conversation.Conversation, error) {
	panic("meta 桩不该被调到: ConversationsAPI")
}

func (stubConversationsAPI) ListMessages(ctx context.Context, conversationID string, afterSeq int64, limit int) ([]conversation.Message, error) {
	panic("meta 桩不该被调到: ConversationsAPI")
}

type stubCorpusAPI struct{}

func (stubCorpusAPI) Status(ctx context.Context) (corpus.Status, error) {
	panic("meta 桩不该被调到: CorpusAPI")
}

func (stubCorpusAPI) List(ctx context.Context, q corpus.ListQuery) (corpus.Page, error) {
	panic("meta 桩不该被调到: CorpusAPI")
}

func (stubCorpusAPI) Facets(ctx context.Context, q corpus.ListQuery) (corpus.Facets, error) {
	panic("meta 桩不该被调到: CorpusAPI")
}

func (stubCorpusAPI) Get(ctx context.Context, id string) (corpus.Entry, []corpus.Confirmation, error) {
	panic("meta 桩不该被调到: CorpusAPI")
}

func (stubCorpusAPI) Adoptions(ctx context.Context, entryID string) ([]corpus.Adoption, error) {
	panic("meta 桩不该被调到: CorpusAPI")
}

func (stubCorpusAPI) Create(ctx context.Context, d corpus.Draft) (corpus.Entry, error) {
	panic("meta 桩不该被调到: CorpusAPI")
}

func (stubCorpusAPI) Update(ctx context.Context, id string, p corpus.Patch) (corpus.Entry, error) {
	panic("meta 桩不该被调到: CorpusAPI")
}

func (stubCorpusAPI) Delete(ctx context.Context, id string) (corpus.Entry, error) {
	panic("meta 桩不该被调到: CorpusAPI")
}

func (stubCorpusAPI) Search(ctx context.Context, q corpus.Query) (corpus.Result, error) {
	panic("meta 桩不该被调到: CorpusAPI")
}

func (stubCorpusAPI) Import(ctx context.Context, md string, scenario *string) (corpus.ImportResult, error) {
	panic("meta 桩不该被调到: CorpusAPI")
}

func (stubCorpusAPI) PreviewImport(ctx context.Context, docs []string) ([][]corpus.ImportSection, error) {
	panic("meta 桩不该被调到: CorpusAPI")
}

type stubCredentialAudit struct{}

func (stubCredentialAudit) Append(ctx context.Context, e audit.Event) (int64, error) {
	panic("meta 桩不该被调到: CredentialAudit")
}

type stubCredentialsAPI struct{}

func (stubCredentialsAPI) SaveIdentities(ctx context.Context, host string, ids []credential.Identity) error {
	panic("meta 桩不该被调到: CredentialsAPI")
}

func (stubCredentialsAPI) GetIdentitiesByHost(ctx context.Context, host string) ([]credential.Identity, error) {
	panic("meta 桩不该被调到: CredentialsAPI")
}

func (stubCredentialsAPI) DeleteIdentity(ctx context.Context, host, name string) (bool, error) {
	panic("meta 桩不该被调到: CredentialsAPI")
}

func (stubCredentialsAPI) ListHosts(ctx context.Context) ([]credential.HostSummary, error) {
	panic("meta 桩不该被调到: CredentialsAPI")
}

type stubDataStoresAPI struct{}

func (stubDataStoresAPI) Postgres(ctx context.Context) (db.PostgresStatus, error) {
	panic("meta 桩不该被调到: DataStoresAPI")
}

func (stubDataStoresAPI) RedisStatus(ctx context.Context) (db.RedisStatus, error) {
	panic("meta 桩不该被调到: DataStoresAPI")
}

type stubEventStream struct{}

func (stubEventStream) Subscribe(ctx context.Context, conversationID string) EventSubscription {
	panic("meta 桩不该被调到: EventStream")
}

type stubExplorationGraphAPI struct{}

func (stubExplorationGraphAPI) ListNodesByTask(ctx context.Context, taskID string, kind string) ([]explorationgraph.Node, error) {
	panic("meta 桩不该被调到: ExplorationGraphAPI")
}

func (stubExplorationGraphAPI) ListEdgesByTask(ctx context.Context, taskID string) ([]explorationgraph.Edge, error) {
	panic("meta 桩不该被调到: ExplorationGraphAPI")
}

func (stubExplorationGraphAPI) ListVerificationsByTask(ctx context.Context, taskID string, limit int) ([]explorationgraph.Verification, error) {
	panic("meta 桩不该被调到: ExplorationGraphAPI")
}

func (stubExplorationGraphAPI) NodeApprovals(ctx context.Context, taskID string) (map[string]approval.Request, error) {
	panic("meta 桩不该被调到: ExplorationGraphAPI")
}

func (stubExplorationGraphAPI) Settlement(ctx context.Context, taskID string) (explorationgraph.Settlement, error) {
	panic("meta 桩不该被调到: ExplorationGraphAPI")
}

func (stubExplorationGraphAPI) Leads(ctx context.Context, taskID string) ([]explorationgraph.Lead, error) {
	panic("meta 桩不该被调到: ExplorationGraphAPI")
}

type stubFindingsAPI struct{}

func (stubFindingsAPI) ListAll(ctx context.Context, f finding.LedgerFilter) ([]finding.LedgerRow, error) {
	panic("meta 桩不该被调到: FindingsAPI")
}

func (stubFindingsAPI) StatFiltered(ctx context.Context, f finding.LedgerFilter) (finding.Stat, error) {
	panic("meta 桩不该被调到: FindingsAPI")
}

func (stubFindingsAPI) CountAll(ctx context.Context, f finding.LedgerFilter) (int, error) {
	panic("meta 桩不该被调到: FindingsAPI")
}

func (stubFindingsAPI) GetLedgerRow(ctx context.Context, id string) (finding.LedgerRow, error) {
	panic("meta 桩不该被调到: FindingsAPI")
}

func (stubFindingsAPI) TaskFacets(ctx context.Context, f finding.LedgerFilter, goalQuery string, limit int) ([]finding.TaskFacet, bool, error) {
	panic("meta 桩不该被调到: FindingsAPI")
}

func (stubFindingsAPI) ClassFacets(ctx context.Context, f finding.LedgerFilter) ([]finding.ClassFacet, error) {
	panic("meta 桩不该被调到: FindingsAPI")
}

func (stubFindingsAPI) UpdateTriage(ctx context.Context, id, status, severity, note string) (finding.Finding, error) {
	panic("meta 桩不该被调到: FindingsAPI")
}

type stubFollowUpAPI struct{}

func (stubFollowUpAPI) HandleMessage(ctx context.Context, conversationID, content string, attachments []attachment.Ref, scenario *string, askOnly bool, refs, mentions []string) (intent string, err error) {
	panic("meta 桩不该被调到: FollowUpAPI")
}

type stubGovernanceAPI struct{}

func (stubGovernanceAPI) DecideApproval(ctx context.Context, taskID, approvalID string, d approval.Decision) (approval.Request, error) {
	panic("meta 桩不该被调到: GovernanceAPI")
}

func (stubGovernanceAPI) UpdateBatchConstraints(ctx context.Context, assignmentID, text string) error {
	panic("meta 桩不该被调到: GovernanceAPI")
}

type stubKeyDecrypter struct{}

func (stubKeyDecrypter) Decrypt(sealed []byte) (string, error) {
	panic("meta 桩不该被调到: KeyDecrypter")
}

type stubKeyEncrypter struct{}

func (stubKeyEncrypter) Encrypt(plaintext string) ([]byte, error) {
	panic("meta 桩不该被调到: KeyEncrypter")
}

type stubLLMUsageAggregator struct{}

func (stubLLMUsageAggregator) Flush(ctx context.Context) error {
	panic("meta 桩不该被调到: LLMUsageAggregator")
}

func (stubLLMUsageAggregator) AggregateAll(ctx context.Context, f llminvocation.ListFilter) (llminvocation.Aggregate, error) {
	panic("meta 桩不该被调到: LLMUsageAggregator")
}

func (stubLLMUsageAggregator) AggregateByRole(ctx context.Context, f llminvocation.ListFilter) ([]llminvocation.RoleAggregate, error) {
	panic("meta 桩不该被调到: LLMUsageAggregator")
}

type stubLiveRunReader struct{}

func (stubLiveRunReader) LiveByTask(ctx context.Context, taskID string) (*agentrun.Run, error) {
	panic("meta 桩不该被调到: LiveRunReader")
}

type stubLogsAPI struct{}

func (stubLogsAPI) LogProcesses() []logx.ProcessInfo { panic("meta 桩不该被调到: LogsAPI") }

func (stubLogsAPI) ReadLogs(q logx.ReadQuery) (logx.ReadResult, error) {
	panic("meta 桩不该被调到: LogsAPI")
}

type stubModelAPI struct{}

func (stubModelAPI) ListProviders(ctx context.Context, onlyEnabled bool) ([]llmconfig.Provider, error) {
	panic("meta 桩不该被调到: ModelAPI")
}

func (stubModelAPI) ProviderByCode(ctx context.Context, code string) (llmconfig.Provider, error) {
	panic("meta 桩不该被调到: ModelAPI")
}

func (stubModelAPI) CreateProvider(ctx context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error) {
	panic("meta 桩不该被调到: ModelAPI")
}

func (stubModelAPI) UpdateProvider(ctx context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error) {
	panic("meta 桩不该被调到: ModelAPI")
}

func (stubModelAPI) DeleteProvider(ctx context.Context, code string) (llmconfig.Provider, error) {
	panic("meta 桩不该被调到: ModelAPI")
}

func (stubModelAPI) ListPoolMembers(ctx context.Context) ([]llmconfig.PoolMember, error) {
	panic("meta 桩不该被调到: ModelAPI")
}

func (stubModelAPI) SetPool(ctx context.Context, role string, members []llmconfig.PoolMemberParams) ([]llmconfig.PoolMember, error) {
	panic("meta 桩不该被调到: ModelAPI")
}

func (stubModelAPI) ClearPool(ctx context.Context, role string) ([]llmconfig.PoolMember, error) {
	panic("meta 桩不该被调到: ModelAPI")
}

func (stubModelAPI) RetrievalModel(ctx context.Context) (llmconfig.RetrievalModel, error) {
	panic("meta 桩不该被调到: ModelAPI")
}

func (stubModelAPI) SetRetrievalModel(ctx context.Context, p llmconfig.RetrievalParams) (llmconfig.RetrievalModel, error) {
	panic("meta 桩不该被调到: ModelAPI")
}

func (stubModelAPI) ClearRetrievalKey(ctx context.Context) (bool, error) {
	panic("meta 桩不该被调到: ModelAPI")
}

type stubModelCallsAPI struct{}

func (stubModelCallsAPI) Flush(ctx context.Context) error {
	panic("meta 桩不该被调到: ModelCallsAPI")
}

func (stubModelCallsAPI) ListAll(ctx context.Context, f llminvocation.ListFilter) ([]llminvocation.Invocation, error) {
	panic("meta 桩不该被调到: ModelCallsAPI")
}

func (stubModelCallsAPI) CountAll(ctx context.Context, f llminvocation.ListFilter) (int, error) {
	panic("meta 桩不该被调到: ModelCallsAPI")
}

func (stubModelCallsAPI) AggregateAll(ctx context.Context, f llminvocation.ListFilter) (llminvocation.Aggregate, error) {
	panic("meta 桩不该被调到: ModelCallsAPI")
}

func (stubModelCallsAPI) Facets(ctx context.Context, f llminvocation.ListFilter) (llminvocation.Facets, error) {
	panic("meta 桩不该被调到: ModelCallsAPI")
}

func (stubModelCallsAPI) GetDetailByID(ctx context.Context, id int64) (llminvocation.Invocation, error) {
	panic("meta 桩不该被调到: ModelCallsAPI")
}

type stubOpAudit struct{}

func (stubOpAudit) Append(ctx context.Context, e audit.Event) (int64, error) {
	panic("meta 桩不该被调到: OpAudit")
}

type stubOverviewAPI struct{}

func (stubOverviewAPI) Snapshot(ctx context.Context, q overview.Query) (overview.Snapshot, error) {
	panic("meta 桩不该被调到: OverviewAPI")
}

type stubProviderProber struct{}

func (stubProviderProber) Diagnose(ctx context.Context, spec ProviderProbeSpec) (Diagnosis, error) {
	panic("meta 桩不该被调到: ProviderProber")
}

func (stubProviderProber) ListModels(ctx context.Context, spec ProviderProbeSpec) (ModelList, error) {
	panic("meta 桩不该被调到: ProviderProber")
}

type stubProxyStatusAPI struct{}

func (stubProxyStatusAPI) Get(ctx context.Context) (proxystatus.Record, bool, error) {
	panic("meta 桩不该被调到: ProxyStatusAPI")
}

type stubProxyTrafficAPI struct{}

func (stubProxyTrafficAPI) CountSince(ctx context.Context, since time.Time) (int, error) {
	panic("meta 桩不该被调到: ProxyTrafficAPI")
}

type stubRetrievalDiagnoser struct{}

func (stubRetrievalDiagnoser) DiagnoseRetrieval(ctx context.Context, spec RetrievalProbeSpec) (RetrievalDiagnosis, error) {
	panic("meta 桩不该被调到: RetrievalDiagnoser")
}

type stubRetrievalHealthReader struct{}

func (stubRetrievalHealthReader) Get(ctx context.Context) (retrievalstatus.Record, bool, error) {
	panic("meta 桩不该被调到: RetrievalHealthReader")
}

type stubRetrievalModelIndex struct{}

func (stubRetrievalModelIndex) KickVectorBackfill() {
	panic("meta 桩不该被调到: RetrievalModelIndex")
}

type stubRunnerRegistryAPI struct{}

func (stubRunnerRegistryAPI) Runners() ([]worker.Runner, error) {
	panic("meta 桩不该被调到: RunnerRegistryAPI")
}

type stubSandboxInventoryAPI struct{}

func (stubSandboxInventoryAPI) Inventory(ctx context.Context) (sandbox.Inventory, error) {
	panic("meta 桩不该被调到: SandboxInventoryAPI")
}

type stubScenarioAPI struct{}

func (stubScenarioAPI) ScenarioDetails(ctx context.Context) ([]configstore.ScenarioDetail, error) {
	panic("meta 桩不该被调到: ScenarioAPI")
}

func (stubScenarioAPI) ScenarioDetail(ctx context.Context, code string) (configstore.ScenarioDetail, error) {
	panic("meta 桩不该被调到: ScenarioAPI")
}

func (stubScenarioAPI) CreateScenario(ctx context.Context, sc scenariostore.Scenario) (scenariostore.Scenario, error) {
	panic("meta 桩不该被调到: ScenarioAPI")
}

func (stubScenarioAPI) PatchScenario(ctx context.Context, code string, changes override.Document) (scenariostore.Scenario, error) {
	panic("meta 桩不该被调到: ScenarioAPI")
}

func (stubScenarioAPI) ResetScenario(ctx context.Context, code string, fields ...string) (scenariostore.Scenario, error) {
	panic("meta 桩不该被调到: ScenarioAPI")
}

func (stubScenarioAPI) DeleteScenario(ctx context.Context, code string) (scenariostore.Scenario, error) {
	panic("meta 桩不该被调到: ScenarioAPI")
}

func (stubScenarioAPI) DeletedScenarios(ctx context.Context) ([]scenariostore.Scenario, error) {
	panic("meta 桩不该被调到: ScenarioAPI")
}

func (stubScenarioAPI) RestoreScenario(ctx context.Context, code string) (scenariostore.Scenario, error) {
	panic("meta 桩不该被调到: ScenarioAPI")
}

type stubSchedulesAPI struct{}

func (stubSchedulesAPI) List(ctx context.Context) ([]cronschedule.Schedule, error) {
	panic("meta 桩不该被调到: SchedulesAPI")
}

func (stubSchedulesAPI) SetEnabled(ctx context.Context, id string, enabled bool) (cronschedule.Schedule, error) {
	panic("meta 桩不该被调到: SchedulesAPI")
}

func (stubSchedulesAPI) Delete(ctx context.Context, id string) (cronschedule.Schedule, error) {
	panic("meta 桩不该被调到: SchedulesAPI")
}

type stubSearchServicesAPI struct{}

func (stubSearchServicesAPI) List(ctx context.Context) ([]search.Record, error) {
	panic("meta 桩不该被调到: SearchServicesAPI")
}

func (stubSearchServicesAPI) Get(ctx context.Context, id string) (search.Record, error) {
	panic("meta 桩不该被调到: SearchServicesAPI")
}

func (stubSearchServicesAPI) Create(ctx context.Context, p search.Params) (search.Record, error) {
	panic("meta 桩不该被调到: SearchServicesAPI")
}

func (stubSearchServicesAPI) Update(ctx context.Context, id string, p search.Params) (search.Record, error) {
	panic("meta 桩不该被调到: SearchServicesAPI")
}

func (stubSearchServicesAPI) Delete(ctx context.Context, id string) (search.Record, error) {
	panic("meta 桩不该被调到: SearchServicesAPI")
}

func (stubSearchServicesAPI) Reorder(ctx context.Context, ids []string) error {
	panic("meta 桩不该被调到: SearchServicesAPI")
}

func (stubSearchServicesAPI) AnyEnabled(ctx context.Context, t search.Target) (bool, error) {
	panic("meta 桩不该被调到: SearchServicesAPI")
}

type stubSettingsAPI struct{}

func (stubSettingsAPI) Detail(ctx context.Context, g settingstore.Group) (settingstore.GroupDetail, error) {
	panic("meta 桩不该被调到: SettingsAPI")
}

func (stubSettingsAPI) Patch(ctx context.Context, g settingstore.Group, changes override.Document) error {
	panic("meta 桩不该被调到: SettingsAPI")
}

func (stubSettingsAPI) Reset(ctx context.Context, g settingstore.Group, fields ...string) error {
	panic("meta 桩不该被调到: SettingsAPI")
}

type stubSkillAPI struct{}

func (stubSkillAPI) SkillDetails(ctx context.Context) ([]configstore.SkillDetail, error) {
	panic("meta 桩不该被调到: SkillAPI")
}

func (stubSkillAPI) SkillDetail(ctx context.Context, code string) (configstore.SkillDetail, error) {
	panic("meta 桩不该被调到: SkillAPI")
}

func (stubSkillAPI) CreateSkill(ctx context.Context, sk skillstore.Skill) (skillstore.Skill, error) {
	panic("meta 桩不该被调到: SkillAPI")
}

func (stubSkillAPI) PatchSkill(ctx context.Context, code string, changes override.Document) (skillstore.Skill, error) {
	panic("meta 桩不该被调到: SkillAPI")
}

func (stubSkillAPI) ResetSkill(ctx context.Context, code string, fields ...string) (skillstore.Skill, error) {
	panic("meta 桩不该被调到: SkillAPI")
}

func (stubSkillAPI) DeleteSkill(ctx context.Context, code string) (skillstore.Skill, error) {
	panic("meta 桩不该被调到: SkillAPI")
}

func (stubSkillAPI) DeletedSkills(ctx context.Context) ([]skillstore.Skill, error) {
	panic("meta 桩不该被调到: SkillAPI")
}

func (stubSkillAPI) RestoreSkill(ctx context.Context, code string) (skillstore.Skill, error) {
	panic("meta 桩不该被调到: SkillAPI")
}

func (stubSkillAPI) Agents(ctx context.Context) ([]agent.Agent, error) {
	panic("meta 桩不该被调到: SkillAPI")
}

func (stubSkillAPI) SetAgentMembership(ctx context.Context, code, field, elem string, on bool) (agent.Agent, error) {
	panic("meta 桩不该被调到: SkillAPI")
}

type stubTaskControlAPI struct{}

func (stubTaskControlAPI) PauseTask(ctx context.Context, taskID string) error {
	panic("meta 桩不该被调到: TaskControlAPI")
}

func (stubTaskControlAPI) ResumeTask(ctx context.Context, taskID string) error {
	panic("meta 桩不该被调到: TaskControlAPI")
}

func (stubTaskControlAPI) StopTask(ctx context.Context, taskID string) (string, error) {
	panic("meta 桩不该被调到: TaskControlAPI")
}

type stubTaskDispatchAPI struct{}

func (stubTaskDispatchAPI) DispatchAssignment(ctx context.Context, b Batch) (assignmentID string, items []DispatchedTask, err error) {
	panic("meta 桩不该被调到: TaskDispatchAPI")
}

func (stubTaskDispatchAPI) CreateSchedule(ctx context.Context, b Batch, cronExpr string) (cronschedule.Schedule, error) {
	panic("meta 桩不该被调到: TaskDispatchAPI")
}

type stubTaskReader struct{}

func (stubTaskReader) GetByID(ctx context.Context, id string) (task.Task, error) {
	panic("meta 桩不该被调到: TaskReader")
}

type stubTaskStatusResolver struct{}

func (stubTaskStatusResolver) TaskStatus(ctx context.Context, taskID string) (string, bool) {
	panic("meta 桩不该被调到: TaskStatusResolver")
}

type stubTaskSteeringAPI struct{}

func (stubTaskSteeringAPI) AdjustGoal(ctx context.Context, taskID, goal string) (adjusted bool, err error) {
	panic("meta 桩不该被调到: TaskSteeringAPI")
}

func (stubTaskSteeringAPI) AssignAction(ctx context.Context, taskID, instruction string) (string, error) {
	panic("meta 桩不该被调到: TaskSteeringAPI")
}

func (stubTaskSteeringAPI) RejectAction(ctx context.Context, taskID, actionID, reason string) error {
	panic("meta 桩不该被调到: TaskSteeringAPI")
}

type stubTasksAPI struct{}

func (stubTasksAPI) ListFiltered(ctx context.Context, f task.ListFilter) ([]task.Summary, error) {
	panic("meta 桩不该被调到: TasksAPI")
}

func (stubTasksAPI) CountFiltered(ctx context.Context, f task.ListFilter) (int, error) {
	panic("meta 桩不该被调到: TasksAPI")
}

func (stubTasksAPI) GetSummary(ctx context.Context, id string) (task.Summary, error) {
	panic("meta 桩不该被调到: TasksAPI")
}

func (stubTasksAPI) ListEndings(ctx context.Context, id string) ([]task.EndingRecord, error) {
	panic("meta 桩不该被调到: TasksAPI")
}

type stubToolCatalogAPI struct{}

func (stubToolCatalogAPI) List(ctx context.Context, p toolstore.ListParams) ([]toolstore.Definition, error) {
	panic("meta 桩不该被调到: ToolCatalogAPI")
}

func (stubToolCatalogAPI) Count(ctx context.Context, p toolstore.ListParams) (int, error) {
	panic("meta 桩不该被调到: ToolCatalogAPI")
}

func (stubToolCatalogAPI) Get(ctx context.Context, name string) (toolstore.Definition, error) {
	panic("meta 桩不该被调到: ToolCatalogAPI")
}

type stubToolUsageAggregator struct{}

func (stubToolUsageAggregator) AggregateByTask(ctx context.Context, taskID string) (toolinvocation.Aggregate, error) {
	panic("meta 桩不该被调到: ToolUsageAggregator")
}

func (stubToolUsageAggregator) AggregateByTaskRole(ctx context.Context, taskID string) ([]toolinvocation.RoleAggregate, error) {
	panic("meta 桩不该被调到: ToolUsageAggregator")
}

type stubTrafficAPI struct{}

func (stubTrafficAPI) ListPagedGlobal(ctx context.Context, f traffic.ProxyListFilter) ([]traffic.ProxySummary, error) {
	panic("meta 桩不该被调到: TrafficAPI")
}

func (stubTrafficAPI) CountGlobal(ctx context.Context, f traffic.ProxyListFilter) (int, error) {
	panic("meta 桩不该被调到: TrafficAPI")
}

func (stubTrafficAPI) DistinctContentTypes(ctx context.Context) ([]string, error) {
	panic("meta 桩不该被调到: TrafficAPI")
}

func (stubTrafficAPI) GetByID(ctx context.Context, id int64) (traffic.ProxyTraffic, error) {
	panic("meta 桩不该被调到: TrafficAPI")
}

type stubWorkItemResolver struct{}

func (stubWorkItemResolver) WorkItems(ctx context.Context, taskID string, ids []string) ([]workgroup.Ref, error) {
	panic("meta 桩不该被调到: WorkItemResolver")
}

type stubWorkgroupAPI struct{}

func (stubWorkgroupAPI) Workgroup(ctx context.Context, id string, accountID int64) (conversation.Workgroup, error) {
	panic("meta 桩不该被调到: WorkgroupAPI")
}

func (stubWorkgroupAPI) AnnouncementHistory(ctx context.Context, id string) ([]conversation.Announcement, error) {
	panic("meta 桩不该被调到: WorkgroupAPI")
}

func (stubWorkgroupAPI) ChangeAnnouncement(ctx context.Context, id string, accountID, version int64, content *string) (int64, *conversation.Message, error) {
	panic("meta 桩不该被调到: WorkgroupAPI")
}

type stubWorkspaceLabelsAPI struct{}

func (stubWorkspaceLabelsAPI) DirectoryLabels(ctx context.Context, assignmentIDs, taskIDs []string) (map[string]string, map[string]string, error) {
	panic("meta 桩不该被调到: WorkspaceLabelsAPI")
}
