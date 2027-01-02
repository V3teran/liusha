package main

import "time"

// ===== TSecBench 答题 API wire 结构（见平台《TSecBench API 接入文档》§5）=====

// challenge 是 GET /openapi/v1/challenges 的单题形状。
type challenge struct {
	UniqueCode       string   `json:"unique_code"`
	Description      string   `json:"description"`
	Difficulty       string   `json:"difficulty"` // easy/medium/hard
	Level            int      `json:"level"`
	TotalScore       int      `json:"total_score"`
	FlagCount        int      `json:"flag_count"`
	CorrectFlagCount int      `json:"correct_flag_count"`
	IsCompleted      bool     `json:"is_completed"`
	ContainerStatus  string   `json:"container_status"` // pending/available/stop_pending/stopped
	ContainerAddr    []string `json:"container_addr"`   // 仅 available 时非空
}

// startResp 是 POST /challenges/start 的响应。
type startResp struct {
	UniqueCode    string   `json:"unique_code"`
	ContainerAddr []string `json:"container_addr"`
}

// submitResp 是 POST /challenges/submit 的响应。
type submitResp struct {
	Correct          bool `json:"correct"`
	Awarded          int  `json:"awarded"`
	CumulativeScore  int  `json:"cumulative_score"`
	CorrectFlagCount int  `json:"correct_flag_count"`
	TotalFlagCount   int  `json:"total_flag_count"`
	MatchedFlagIndex *int `json:"matched_flag_index"`
}

// closeResp 是 POST /challenges/close 的响应。closed 用指针：响应体为空时「没关掉」与
// 「没交回这个字段」要分得开。
type closeResp struct {
	UniqueCode string `json:"unique_code"`
	Closed     *bool  `json:"closed"`
}

// vpnPrecheckResp 是 VPN 预检 GET http://10.0.100.58 的响应。
type vpnPrecheckResp struct {
	ClientIP string `json:"client_ip"`
	Status   string `json:"status"` // "ok" 才算连通
	Time     string `json:"time"`
}

// ===== liusha API wire 结构 =====

// dispatchResp 是 POST /api/tasks 的响应（briefs 建任务，一个 brief 一个 task）。
type dispatchResp struct {
	Tasks []struct {
		TaskID         string `json:"task_id"`
		ConversationID string `json:"conversation_id"`
	} `json:"tasks"`
}

// taskStatusResp 是 GET /api/tasks/:id 的部分字段（只取调度所需）。
type taskStatusResp struct {
	Status string `json:"status"` // active/completed/aborted
	// Ending 是任务因何结束（converged / budget / timeout / stopped / failed / retries）：同是
	// completed，规划收敛与动作预算用尽是两种结局，评测记录要分得开。进行中为空。
	Ending string `json:"ending"`
	Paused bool   `json:"paused"`
	// PendingApprovals 是等人批准的条数：大于 0 时任务停在人工审批上，没有人批就不会动。
	PendingApprovals int `json:"pending_approvals"`
}

// findingClassFlag 是漏洞台账里 flag 类发现的类型取值（评估者坐实 flag 时填的类别）。
const findingClassFlag = "flag"

// findingRow 是 GET /api/findings 的一行（只取 flag 提取所需）。台账是坐实结果的交付物：
// 一行一条坐实的主张，summary 是主张陈述原文。seq 是对外顺序号，单调递增。
type findingRow struct {
	Seq     int64  `json:"seq"`
	Class   string `json:"class"`
	Summary string `json:"summary"`
}

// runStatusPending 是 run 还在排队、没被 runner 领走时的状态。排队中的 run 心跳不续约
// （从开跑才起算），按心跳判会把排队的任务误杀成停摆。
const runStatusPending = "pending"

// runInfo 是 GET /api/tasks/:id/run 里任务当前存活的一轮 run。heartbeat_at 是持有它的进程
// 最近一次续约的存活心跳——liusha 的运行恢复器就凭它判定这轮还在不在被推进。
type runInfo struct {
	ID          string    `json:"id"`
	Status      string    `json:"status"` // pending/running
	HeartbeatAt time.Time `json:"heartbeat_at"`
}

// ===== liusha 模型接入 API wire 结构（托管模式自举用）=====

// providerBody 是建 / 改 provider 与实测共用的请求体。api_key 是明文，只在这次请求里，
// 由 liusha 加密落库、不回显。整数项为 0 / 指针为 nil 表示不填，由 liusha 取缺省。
type providerBody struct {
	Code             string `json:"code,omitempty"`
	Type             string `json:"type"`
	BaseURL          string `json:"base_url"`
	DefaultModel     string `json:"default_model"`
	APIKey           string `json:"api_key"`
	AuthScheme       string `json:"auth_scheme,omitempty"`
	OutputLimitParam string `json:"output_limit_param,omitempty"`
	MaxTokens        int    `json:"max_tokens,omitempty"`
	ReasoningEffort  string `json:"reasoning_effort,omitempty"`
	SupportsTools    bool   `json:"supports_tools"`
	SupportsVision   bool   `json:"supports_vision"`
	ContextWindow    int    `json:"context_window,omitempty"`
	Concurrency      *int   `json:"concurrency,omitempty"`
	DisplayName      string `json:"display_name"`
	Description      string `json:"description,omitempty"`
	Enabled          bool   `json:"enabled"`
}

// diagnosis 是 POST /api/models/providers/diagnose 的响应：是否打通、逐项结果、协商出的画像，
// 以及「换个写法能通」的建议。
type diagnosis struct {
	OK         bool                 `json:"ok"`
	BaseURL    string               `json:"base_url"`
	Steps      []diagnosisStep      `json:"steps"`
	Profile    *diagnosisProfile    `json:"profile"`
	Suggestion *diagnosisSuggestion `json:"suggestion"`
}

type diagnosisStep struct {
	Key    string `json:"key"`
	Status string `json:"status"` // ok / fail / warn / skip
	Detail string `json:"detail"`
}

type diagnosisProfile struct {
	AuthScheme       string `json:"auth_scheme"`
	OutputLimitParam string `json:"output_limit_param"`
	SupportsTools    *bool  `json:"supports_tools"` // 测不出结论时为空
}

type diagnosisSuggestion struct {
	Type       string `json:"type"`
	BaseURL    string `json:"base_url"`
	AuthScheme string `json:"auth_scheme"`
	Reason     string `json:"reason"`
}

// poolsResp 是 GET /api/models/pools 的响应：每个调用者角色一张池（缺省池 default 在内）。
type poolsResp struct {
	Pools []pool `json:"pools"`
}

type pool struct {
	Role    string       `json:"role"`
	Members []poolMember `json:"members"`
}

type poolMember struct {
	ProviderCode string `json:"provider_code"`
	Tier         int    `json:"tier"`
}
