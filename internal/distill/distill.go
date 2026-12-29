// Package distill 实现任务收尾的经验沉淀：从一个自然收敛的任务过程里提炼跨任务经验，并与
// 知识库已有条目整合后写入。
//
// 经验的门槛：经验只能来自付出过代价的地方（证伪的主张、失败或被否决的动作、做完却没有任何
// 产出的动作），而且不是常识、去掉本目标特有的细节后仍然成立。没有吃过亏的任务不调用 LLM；
// 每条经验必须按编号引用至少一条弯路材料，引用不成立的由代码丢弃；每个任务至多 3 条。
//
// 两步完成：
//  1. 提炼：依据编号的材料与任务场景生成候选经验，并判定每条是否依赖场景的规定——依赖的只
//     对同一场景的任务可见，否则为通用。
//  2. 整合：为每条候选检索知识库里最接近的已有条目，判定是新增、印证、修订，还是把彼此重复的
//     已有条目合成一条。人工内容只能被印证。整合在知识库写锁下进行，并发的两次整合不会写出
//     重复知识。
//
// 被终止的任务不沉淀（过程性结论可能误导后续任务）。
package distill

import (
	"context"
	"errors"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/task"
)

// TaskReader 读取任务行（取场景快照）。
type TaskReader interface {
	GetByID(ctx context.Context, id string) (task.Task, error)
}

// GraphReader 是沉淀读取探索图所需的方法。
type GraphReader interface {
	ListNodesByKind(ctx context.Context, taskID string, kind core.NodeKind) ([]explorationgraph.Node, error)
	ListEdgesByTask(ctx context.Context, taskID string) ([]explorationgraph.Edge, error)
	RootObjectiveOf(ctx context.Context, taskID string) (explorationgraph.Node, bool, error)
	Approval(ctx context.Context, id string) (approval.Request, error)
}

// Service 是任务经验沉淀服务（runner 装配一次，任务自然收敛后由队列调用）。
type Service struct {
	router *fwllm.Router
	role   fwllm.CallRole // 本角色的模型池键（固定为 distill）
	graph  GraphReader
	tasks  TaskReader
	corpus *corpus.Service
	// adoptions 是采用回执的读写（知识库在沉淀这里的窄面）；没有装配知识库时为 nil。
	adoptions AdoptionLedger
	logger    zerolog.Logger
}

// AdoptionLedger 是经验沉淀要用的采用回执：读出一个任务里哪些动作用到了哪条知识，按动作的
// 结局落定它们。*corpus.Service 满足。
type AdoptionLedger interface {
	AdoptionsOfTask(ctx context.Context, taskID string) ([]corpus.Adoption, error)
	SettleAdoptions(ctx context.Context, taskID string, outcomes map[string]corpus.AdoptionOutcome) error
}

// New 构造经验沉淀服务。kb 可为 nil（单测、没有装配知识库的部署）：此时不读不记采用回执。
func New(router *fwllm.Router, graph GraphReader, tasks TaskReader, kb *corpus.Service, logger zerolog.Logger) *Service {
	s := &Service{
		router: router,
		role:   fwllm.CallDistill,
		graph:  graph,
		tasks:  tasks,
		corpus: kb,
		logger: logger.With().Str("component", "distill").Logger(),
	}
	if kb != nil {
		s.adoptions = kb // 不直接把可能为 nil 的指针交给接口：那是一个非空的接口包着空指针
	}
	return s
}

// Outcome 是一次沉淀的结果。
type Outcome struct {
	Added     int
	Confirmed int
	Revised   int // 修订与合并后的条目数
	Merged    int // 被合并删除的条目数
}

// Total 是写入、印证或改写的知识条数。
func (o Outcome) Total() int { return o.Added + o.Confirmed + o.Revised }

// DistillTask 沉淀一个已自然收敛的任务。任务目标取图上的根目标（运行中调整过也以最终为准），
// 场景取任务行的快照。没有弯路材料时不调 LLM。LLM 调用挂审计归属（role=distill + taskID）。
//
// 沉淀排在队列里，消费时任务可能已被续接（重开）甚至又被终止：图上不再是一段收敛了的过程，
// 不沉淀。写入前再核对一次——提炼要调一次模型，其间任务同样可能被续接。
func (s *Service) DistillTask(ctx context.Context, taskID string) (Outcome, error) {
	ctx = fwllm.WithCallMeta(ctx, fwllm.CallMeta{TaskID: taskID, Role: "distill"})
	tk, settled, err := s.completedTask(ctx, taskID)
	if err != nil || !settled {
		return Outcome{}, err
	}
	materials, err := s.collect(ctx, taskID)
	if err != nil {
		return Outcome{}, fmt.Errorf("采集材料: %w", err)
	}
	if !hasDetour(materials) {
		s.logger.Info().Str("task_id", taskID).Msg("任务过程没有付出代价的地方，无可沉淀的经验")
		return Outcome{}, nil
	}
	root, ok, err := s.graph.RootObjectiveOf(ctx, taskID)
	if err != nil {
		return Outcome{}, fmt.Errorf("读取任务目标: %w", err)
	}
	if !ok {
		return Outcome{}, fmt.Errorf("任务 %s 没有根目标", taskID)
	}

	lessons, err := s.generate(ctx, root.Goal(), tk.Scenario, materials)
	if err != nil {
		return Outcome{}, fmt.Errorf("提炼经验: %w", err)
	}
	if len(lessons) == 0 {
		s.logger.Info().Str("task_id", taskID).Msg("没有过门槛的经验")
		return Outcome{}, nil
	}

	var out Outcome
	err = s.corpus.Exclusive(ctx, func(ctx context.Context) error {
		if _, settled, err := s.completedTask(ctx, taskID); err != nil {
			return err
		} else if !settled {
			return errTaskResumed
		}
		var err error
		out, err = s.consolidate(ctx, tk, lessons)
		return err
	})
	if errors.Is(err, errTaskResumed) {
		// 提炼期间任务被续接：completedTask 已经记了「不沉淀」；这里不再记「完成」——四个计数全是零的
		// 「沉淀完成」会让事后查「为什么这个任务没沉淀出知识」的人先排除「没跑」。
		return Outcome{}, nil
	}
	if err != nil {
		return out, err
	}
	s.logger.Info().Str("task_id", taskID).Int("added", out.Added).Int("confirmed", out.Confirmed).
		Int("revised", out.Revised).Int("merged", out.Merged).Msg("任务经验沉淀完成")
	return out, nil
}

// errTaskResumed：拿到写锁时任务已不是收敛的结局，不沉淀。只是从事务回调里带出的信号，不对外报错。
var errTaskResumed = errors.New("任务在提炼期间被续接，不再沉淀")

// completedTask 读取任务并报告它是否仍是自然收敛的结局（completed）。不是即不沉淀。
func (s *Service) completedTask(ctx context.Context, taskID string) (task.Task, bool, error) {
	tk, err := s.tasks.GetByID(ctx, taskID)
	if err != nil {
		return task.Task{}, false, fmt.Errorf("读取任务: %w", err)
	}
	if tk.Status != task.StatusCompleted {
		s.logger.Info().Str("task_id", taskID).Str("status", string(tk.Status)).
			Msg("任务已不是收敛结局（排队期间被续接或终止），不沉淀")
		return tk, false, nil
	}
	return tk, true, nil
}

// completeInto 发一次 LLM 调用并把回复里的输出对象——带 key 字段的 JSON 对象——解进 v。解析失败
// 记日志并返回 ok=false。它是包内函数而不是方法：方法带不了类型参数。
func completeInto[T any](s *Service, ctx context.Context, system, user, key string, v *T) (bool, error) {
	provider, err := s.router.For(ctx, s.role)
	if err != nil {
		return false, fmt.Errorf("provider: %w", err)
	}
	resp, err := provider.Complete(ctx, fwllm.Request{
		Messages: []fwllm.Message{
			{Role: fwllm.RoleSystem, Content: system},
			{Role: fwllm.RoleUser, Content: user},
		},
	})
	if err != nil {
		return false, fmt.Errorf("complete: %w", err)
	}
	if err := fwllm.FindOutput(resp.Content, v, nil, key); err != nil {
		s.logger.Warn().Err(err).Str("raw", resp.Content).Msg("经验沉淀的 LLM 输出解析失败（按无结果处理）")
		return false, nil
	}
	return true, nil
}
