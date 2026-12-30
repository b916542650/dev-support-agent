// Package model 定义 HTTP 接口、对话编排和知识检索之间传递的数据及调用约定。
package model

import "context"

// Message 表示模型对话中的一条消息，字段名与 Redis 历史记录保持一致。
type Message struct {
	Role    string `json:"role"`    // 消息角色，如用户、助手或系统
	Content string `json:"content"` // 当前角色对应的原文
}

// ChatFunc 按任务选择模型，返回回复正文和本次请求的 Token 总数。
type ChatFunc func(ctx context.Context, task string, messages []Message, temperature float64) (text string, tokens int, err error)

// EmbedFunc 按输入顺序批量生成向量，每条文本对应一行，维度须与知识集合匹配。
type EmbedFunc func(ctx context.Context, texts []string) ([][]float32, error)

// Citation 标识一条可展示的知识来源，既用于实时回复，也随会话消息保存。
type Citation struct {
	Index    int     `json:"index"`     // 当前引用的显示序号，从 1 开始
	DocTitle string  `json:"doc_title"` // 来源文档标题
	Section  string  `json:"section"`   // 片段所属章节或命中的错误码
	Version  string  `json:"version"`   // 检索时的文档版本
	Score    float64 `json:"score"`     // 引用的相关性分数，已知错误码直接命中时为 1
}

// SearchResult 汇总一次混合检索的命中情况、可供模型使用的正文和展示给用户的引用。
type SearchResult struct {
	Context    string     // 按引用顺序拼接且受字符预算限制的上下文
	Citations  []Citation // 与正文编号对应的来源列表
	Hit        bool       // 重排结果非空且向量或重排分数达标
	Candidates int        // 按正文去重并融合后的候选数
	TopScore   float64    // 首条重排结果的分数，无结果时为零
}

// SearchFunc 按问题检索知识。提供错误码时优先精确过滤向量结果，无匹配再放宽查询。
type SearchFunc func(ctx context.Context, query, errorCode string) (SearchResult, error)

// Request 描述一次对话的输入。租户和用户由调用方根据登录身份或评估样例提供。
type Request struct {
	// 本轮原始问题及其所属租户、用户和会话标识。
	Query, TenantID, UserID, ConversationID string
	IsInternal                              bool // 是否以内部客服或管理员身份调用工具
}

// Result 保存本轮回复、路由判定和追踪信息。HTTP 层从中选取字段组成流式事件。
type Result struct {
	Answer      string            `json:"answer"`       // 最终回复正文，前端以此校准分段推送的文本
	Intent      string            `json:"intent"`       // 本轮识别的业务意图，整条流程异常时可能为空
	Confidence  float64           `json:"confidence"`   // 意图识别置信度，用于决定是否先追问
	Citations   []Citation        `json:"citations"`    // 各专业处理分支返回的引用，可能包含多个来源
	Card        map[string]any    `json:"card"`         // 结构化的结论、证据和建议步骤，可为空
	NeedHuman   bool              `json:"need_human"`   // 是否进入人工模式，独立于本轮是否建单
	TicketID    string            `json:"ticket_id"`    // 已创建的工单编号，未建单或创建失败时为空
	TraceID     string            `json:"trace_id"`     // 串联本轮各处理阶段及工具调用的标识
	TotalTokens int               `json:"total_tokens"` // 本轮各阶段记录的 Token 用量之和
	Entities    map[string]string `json:"entities"`     // 本轮提取并与历史合并的请求编号、接口名等信息
	NeedClarify bool              `json:"need_clarify"` // 是否等待用户补齐定位信息或说明意图
	FromCache   bool              `json:"from_cache"`   // 是否直接复用了语义缓存中的答复
}

// Runner 为在线聊天、评估和压测提供同一个对话执行入口。
type Runner interface {
	// Run 执行一轮编排，可能写入会话记忆、链路、用量及工单。
	Run(ctx context.Context, req Request) (Result, error)
}

// EvalFunc 运行标准评估集，返回各项指标与失败案例，供命令行和工作台共用。
type EvalFunc func(ctx context.Context) (map[string]any, error)
