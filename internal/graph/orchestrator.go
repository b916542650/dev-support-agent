// Package graph 用 Eino 有向图串联技术支持流程。各轮请求共用编译后的图，单独维护会话数据、工具权限和调用记录。
package graph

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"dev-support-agent/internal/agent"
	"dev-support-agent/internal/config"
	"dev-support-agent/internal/mcp"
	"dev-support-agent/internal/memory"
	"dev-support-agent/internal/model"
	"dev-support-agent/internal/skill"
	"github.com/cloudwego/eino/compose"
	"github.com/redis/go-redis/v9"
)

// turn 保存单轮请求在各节点间传递的状态。
type turn struct {
	req           model.Request           // 本轮原始请求
	result        model.Result            // 由各节点逐步填充的响应
	trace         *memory.Trace           // 本轮各步骤的耗时、用量和错误
	scope         mcp.Scope               // 随工具调用传递的租户、追踪标识和内部权限
	history       []model.Message         // 本轮开始前的会话消息
	route         []string                // 意图对应的助手列表
	vector        []float32               // 语义缓存未命中时保留查询向量，供回写复用
	outputs       map[string]agent.Output // 按助手名称保存成功返回的结果
	pending       bool                    // 助手建议建单，独立于转人工标记
	ticketMessage string                  // 图执行成功后追加到回答的建单提示
}

// orchestrator 持有共享的流程图、助手和缓存依赖。
type orchestrator struct {
	agents     agent.Specialists              // 各领域助手共用的模型、检索和工具依赖
	cache      memory.Cache                   // 保存会话历史、路由结果和可复用的答复
	cfg        *config.Config                 // 提供意图置信度与语义相似度阈值
	embed      model.EmbedFunc                // 将问题转换为语义缓存查询向量
	graph      compose.Runnable[*turn, *turn] // 编译后供各轮对话复用的 Eino 流程图
	compileErr error                          // 构造阶段留下的编译错误
}

// New 装配助手和工具并编译一次流程图，编译错误由 Run 返回。
func New(db *sql.DB, rdb *redis.Client, cfg *config.Config, chat model.ChatFunc, embed model.EmbedFunc, search model.SearchFunc) model.Runner {
	o := &orchestrator{
		agents: agent.Specialists{
			DB:     db,
			Tools:  mcp.New(db, cfg.ToolTimeout, agent.Mask),
			Chat:   chat,
			Search: search,
		},
		cache: memory.Cache{
			Client: rdb,
		},
		cfg:   cfg,
		embed: embed,
	}
	o.graph, o.compileErr = o.compile()
	return o
}

// compile 连接上下文、路由、助手和收尾节点，追问和语义缓存命中时提前结束图内流程。
func (o *orchestrator) compile() (compose.Runnable[*turn, *turn], error) {
	g := compose.NewGraph[*turn, *turn]()
	nodes := map[string]func(context.Context, *turn) error{
		"load_context": o.load, "intent": o.intent, "clarify": o.clarify, "semantic_cache": o.semantic,
		"specialists": o.specialists, "ticket": o.ticket, "summarize": o.summarize, "security": o.security,
	}
	for name, fn := range nodes {
		if err := g.AddLambdaNode(name, compose.InvokableLambda(func(ctx context.Context, s *turn) (*turn, error) {
			return s, fn(ctx, s)
		})); err != nil {
			return nil, err
		}
	}
	for _, edge := range [][2]string{
		{compose.START, "load_context"}, {"load_context", "intent"}, {"clarify", compose.END},
		{"specialists", "ticket"}, {"ticket", "summarize"}, {"summarize", "security"}, {"security", compose.END},
	} {
		if err := g.AddEdge(edge[0], edge[1]); err != nil {
			return nil, err
		}
	}
	if err := g.AddBranch("intent", compose.NewGraphBranch(func(ctx context.Context, s *turn) (string, error) {
		if s.result.NeedClarify {
			return "clarify", nil
		}
		// 有历史的追问可能依赖上文，仅首轮文档问题可复用跨会话回答。
		if s.result.Intent == "doc_qa" && len(s.history) == 0 {
			return "semantic_cache", nil
		}
		return "specialists", nil
	}, map[string]bool{"clarify": true, "semantic_cache": true, "specialists": true})); err != nil {
		return nil, err
	}
	if err := g.AddBranch("semantic_cache", compose.NewGraphBranch(func(ctx context.Context, s *turn) (string, error) {
		// 命中时直接返回已缓存的文本、引用和卡片，跳过助手和脱敏节点。
		if s.result.FromCache {
			return compose.END, nil
		}
		return "specialists", nil
	}, map[string]bool{compose.END: true, "specialists": true})); err != nil {
		return nil, err
	}
	return g.Compile(context.Background())
}

// load 按会话标识读取历史消息，供意图判断和检索改写使用。
func (o *orchestrator) load(ctx context.Context, s *turn) error {
	history, err := o.cache.History(ctx, s.req.ConversationID)
	s.history = history
	return err
}

// intent 取得路由决策，合并历史实体后再判断是否需要追问。
func (o *orchestrator) intent(ctx context.Context, s *turn) error {
	start := time.Now()
	var d *skill.Decision
	var tokens int
	var err error
	q := s.req.Query
	if len(s.history) == 0 {
		// 路由缓存只按问题查找，存在历史时必须由模型结合上下文重新判断。
		d, err = o.cache.Route(ctx, q)
		if err != nil {
			return err
		}
	}
	if d == nil {
		decision, n, err := agent.Classify(ctx, o.agents.Chat, q, s.history)
		if err != nil {
			return err
		}
		d, tokens = &decision, n
		if len(s.history) == 0 {
			if err = o.cache.StoreRoute(ctx, q, decision); err != nil {
				return err
			}
		}
	}
	elapsed := time.Since(start)
	entities, err := o.cache.Merge(ctx, s.req.ConversationID, d.Entities)
	if err != nil {
		return err
	}
	s.trace.Add(memory.Step{Agent: "intent_router", Input: q, Output: fmt.Sprintf("intent=%s conf=%v entities=%v", d.Intent, d.Confidence, entities), Duration: elapsed, Tokens: tokens})
	r := &s.result
	r.Intent, r.Confidence, r.Entities, s.route = d.Intent, d.Confidence, entities, d.Route
	r.Answer = skill.Clarify(d.Intent, d.Confidence, o.cfg.IntentConfidenceThreshold, entities)
	r.NeedClarify = r.Answer != ""
	return nil
}

// clarify 记录意图节点已生成的追问，本轮无需再调用助手。
func (o *orchestrator) clarify(_ context.Context, s *turn) error {
	s.trace.Add(memory.Step{Agent: "clarify", Input: s.req.Query, Output: s.result.Answer})
	return nil
}

// semantic 对首轮文档问题生成向量，在当前租户的语义缓存中查找相似回答。
func (o *orchestrator) semantic(ctx context.Context, s *turn) error {
	start := time.Now()
	vectors, err := o.embed(ctx, []string{s.req.Query})
	if err != nil {
		return err
	}
	if len(vectors) != 1 || len(vectors[0]) == 0 {
		return errors.New("expected a single nonempty embedding")
	}
	s.vector = vectors[0]
	hit, err := o.cache.Lookup(ctx, s.req.TenantID, s.vector, o.cfg.SemanticCacheSimThreshold)
	if err != nil {
		return err
	}
	msg := "未命中，继续执行 doc_rag"
	if hit != nil {
		s.result.Answer, s.result.Citations, s.result.Card, s.result.FromCache = hit.Answer, hit.Citations, hit.Card, true
		msg = fmt.Sprintf("命中 similarity=%v", hit.Similarity)
	}
	s.trace.Add(memory.Step{Agent: "semantic_cache", Input: s.req.Query, Output: msg, Duration: time.Since(start)})
	return nil
}

// specialists 按路由并发调度助手，等待全部完成后按固定顺序合并成功结果并记录各自的错误。
func (o *orchestrator) specialists(ctx context.Context, s *turn) error {
	q := s.req.Query
	// 闲聊没有专用助手，直接生成简短回复。
	if len(s.route) == 0 {
		start := time.Now()
		text, tokens, err := o.agents.Chat(ctx, "chitchat", []model.Message{
			{Role: "system", Content: "你是 API 平台技术支持助手。对与业务无关的闲聊，礼貌简短回应，并引导用户提出 API 接入/报错/账单等技术支持问题。"},
			{Role: "user", Content: q}}, .5)
		if err != nil {
			return err
		}
		s.result.Answer = strings.TrimSpace(text)
		s.trace.Add(memory.Step{Agent: "general", Input: q, Output: memory.Truncate(s.result.Answer, 120), Tokens: tokens, Duration: time.Since(start)})
		return nil
	}
	type job struct {
		name    string
		output  agent.Output
		elapsed time.Duration
		err     error
	}
	jobs := []job{}
	for _, name := range []string{"api_diagnostic", "billing", "doc_rag"} {
		// 诊断和账单助手会自行检索文档，避免为同一问题额外调度文档助手。
		if slices.Contains(s.route, name) && (name != "doc_rag" || len(jobs) == 0) {
			jobs = append(jobs, job{name: name})
		}
	}
	var wg sync.WaitGroup
	for i := range jobs {
		// 每个协程只写自己的任务结果，待全部结束后再统一更新响应和调用记录。
		j := &jobs[i]
		wg.Go(func() {
			start := time.Now()
			defer func() {
				if p := recover(); p != nil {
					j.err = fmt.Errorf("specialist panic: %v", p)
				}
				j.elapsed = time.Since(start)
			}()
			switch j.name {
			case "api_diagnostic":
				j.output, j.err = o.agents.Diagnose(ctx, s.scope, q, s.result.Entities, s.result.Intent == "rate_limit")
			case "billing":
				j.output, j.err = o.agents.Billing(ctx, s.scope, q, s.result.Entities)
			case "doc_rag":
				j.output, j.err = o.agents.Document(ctx, q, "", s.history)
			}
		})
	}
	wg.Wait()
	// 用户明确要求人工时直接建单，其他意图还要合并各助手的建议。
	s.result.NeedHuman = s.result.Intent == "ticket"
	for _, j := range jobs {
		step := memory.Step{Agent: j.name, Input: q, Duration: j.elapsed, Err: j.err}
		if j.err == nil {
			out := j.output
			step.Output, step.Tokens = memory.Truncate(out.Answer, 160), out.Tokens
			for _, c := range out.Citations {
				step.Docs = append(step.Docs, c.DocTitle)
			}
			s.outputs[j.name] = out
			s.result.Citations = append(s.result.Citations, out.Citations...)
			s.result.NeedHuman = s.result.NeedHuman || out.NeedHuman
			s.pending = s.pending || out.NeedTicket
		}
		s.trace.Add(step)
	}
	return ctx.Err()
}

// ticket 在助手建议建单或需要人工介入时创建工单，优先附上接口诊断，其次使用账单证据。
func (o *orchestrator) ticket(ctx context.Context, s *turn) error {
	if !s.pending && !s.result.NeedHuman {
		return nil
	}
	diagnosis, ok := s.outputs["api_diagnostic"]
	if !ok {
		diagnosis = s.outputs["billing"]
	}
	start := time.Now()
	s.result.TicketID, s.ticketMessage = o.agents.Ticket(ctx, s.scope, s.req, s.result.Intent, s.result.Entities, diagnosis)
	s.trace.Add(memory.Step{Agent: "ticket", Input: s.req.Query, Output: s.ticketMessage, Duration: time.Since(start)})
	return nil
}

// summarize 按诊断、账单、文档的顺序汇总卡片，单张卡片直接复用。
func (o *orchestrator) summarize(ctx context.Context, s *turn) error {
	var cards []*agent.Card
	for _, name := range []string{"api_diagnostic", "billing", "doc_rag"} {
		if card := s.outputs[name].Card; card != nil {
			cards = append(cards, card)
		}
	}
	// 没有卡片时保留已有的闲聊答复，否则使用转接提示。此处不触发建单。
	if len(cards) == 0 {
		if s.result.Answer == "" {
			s.result.Answer = "这个问题我先帮你转接人工技术支持，请稍候。"
		}
		return nil
	}
	card := cards[0]
	if len(cards) > 1 {
		var conclusions []string
		card = &agent.Card{Evidence: []string{}, Steps: []string{}}
		for _, c := range cards {
			conclusions = append(conclusions, c.Conclusion)
			card.Evidence = append(card.Evidence, c.Evidence...)
			card.Steps = append(card.Steps, c.Steps...)
		}
		start := time.Now()
		// 证据和步骤按原顺序拼接，只把结论交给模型合并。
		text, tokens, err := o.agents.Chat(ctx, "summarize", []model.Message{
			{Role: "system", Content: "把以下多条结论合并成一句连贯、无重复、结论先行的中文结论，只输出结论本身。"},
			{Role: "user", Content: strings.Join(conclusions, "\n")}}, .2)
		if err != nil {
			return err
		}
		card.Conclusion = strings.TrimSpace(text)
		s.trace.Add(memory.Step{Agent: "summarize", Output: memory.Truncate(text, 160), Tokens: tokens, Duration: time.Since(start)})
	}
	s.result.Card, s.result.Answer = card.Object(), card.Render()
	return nil
}

// security 记录回复命中的敏感类型，并分别遮盖展示文本和结构化卡片中的敏感值。
func (o *orchestrator) security(_ context.Context, s *turn) error {
	start := time.Now()
	sensitive := agent.Detect(s.result.Answer)
	s.result.Answer = agent.Mask(s.result.Answer)
	if s.result.Card != nil {
		s.result.Card = agent.MaskObject(s.result.Card).(map[string]any)
	}
	s.trace.Add(memory.Step{Agent: "security", Output: fmt.Sprintf("脱敏类型=%v", sensitive), Duration: time.Since(start)})
	return nil
}

// Run 执行一轮技术支持流程，并在图外完成会话记录、调用追踪、用量统计和缓存写入。
func (o *orchestrator) Run(ctx context.Context, req model.Request) (model.Result, error) {
	if o.compileErr != nil {
		return model.Result{}, o.compileErr
	}
	trace := memory.NewTrace(req.TenantID, req.ConversationID)
	s := &turn{req: req, scope: mcp.Scope{TenantID: req.TenantID, TraceID: trace.ID, IsInternal: req.IsInternal}, trace: trace,
		result: model.Result{TraceID: trace.ID, Citations: []model.Citation{}}, outputs: map[string]agent.Output{}}
	if _, err := o.graph.Invoke(ctx, s); err != nil {
		// 请求已取消或超时，直接返回，不再尝试建单。
		if ctx.Err() != nil {
			return model.Result{}, ctx.Err()
		}
		// 图执行出错时尝试建单并返回固定文案，仅保存追踪记录，跳过常规收尾。
		trace.Add(memory.Step{Agent: "fallback", Input: req.Query, Err: err})
		id, _ := o.agents.Ticket(ctx, s.scope, req, "ticket", nil, agent.Output{Evidence: map[string]any{"pipeline_error": err.Error()}})
		display := id
		if display == "" {
			display = "None"
		}
		r := model.Result{Answer: fmt.Sprintf("%s（工单号 %s）", agent.RuleReply(""), display), TraceID: trace.ID, Citations: []model.Citation{}, NeedHuman: true, TicketID: id, TotalTokens: trace.TotalTokens, Entities: map[string]string{}}
		return r, trace.Persist(ctx, o.agents.DB)
	}
	r := s.result
	if s.ticketMessage != "" && !strings.Contains(r.Answer, s.ticketMessage) {
		r.Answer += "\n\n" + s.ticketMessage
	}
	r.TotalTokens = trace.TotalTokens
	// 按顺序写入会话、追踪和用量，后续写入失败不会回滚前面的结果。
	if err := o.cache.Append(ctx, req.ConversationID, req.Query, r.Answer); err != nil {
		return r, err
	}
	if err := trace.Persist(ctx, o.agents.DB); err != nil {
		return r, err
	}
	if err := trace.RecordCost(ctx, o.agents.DB); err != nil {
		return r, err
	}
	// 仅回写未命中缓存、无需追问或转人工且有回答和向量的首轮文档问题。
	if r.Intent == "doc_qa" && !r.NeedClarify && !r.NeedHuman && len(s.history) == 0 && !r.FromCache && r.Answer != "" && s.vector != nil {
		return r, o.cache.StoreAnswer(ctx, req.TenantID, req.Query, s.vector, r)
	}
	return r, nil
}
