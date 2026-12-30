// Package mcp 提供进程内技术支持工具，统一处理调用权限、超时、重试和审计日志。
package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Scope 保存调用方提供的租户、追踪标识和权限，避免由模型参数决定访问范围。
type Scope struct {
	TenantID, TraceID string       // 分别限定数据归属并关联本轮工具日志
	IsInternal        bool         // 允许部分查询跨租户读取，仍不能直接执行高风险变更
	ticket            *ticketWrite // 仅在本次建单及其重试期间共享
}

// Data 表示工具调用的参数或结构化返回值。
type Data = map[string]any

// handler 约定工具实现接收调用上下文、权限范围和业务参数。
type handler func(context.Context, Scope, Data) (Data, error)

// spec 将模型可见的工具定义与实际处理函数和风险级别关联。
type spec struct {
	name, description, category string          // 工具名称、用途说明和业务分类
	schema                      json.RawMessage // 传给模型的 JSON 参数约束
	run                         handler         // 接收调用上下文、访问范围和工具参数的处理函数
	highRisk                    bool            // 限制工具展示及外部调用
}

// Registry 管理进程内工具的注册、执行、重试及调用日志。
type Registry struct {
	db      *sql.DB             // 工具查询、建单和调用日志共用的连接池
	timeout time.Duration       // 单次执行或核实建单结果的时限
	mask    func(string) string // 写入日志前对敏感内容脱敏
	tools   []spec              // 按注册顺序保存的工具定义
}

// OpenAITools 生成 OpenAI 兼容的函数定义，可按需隐藏高风险工具。
func (r *Registry) OpenAITools(includeHighRisk bool) []Data {
	var tools []Data
	for _, spec := range r.tools {
		if spec.highRisk && !includeHighRisk {
			continue
		}
		tools = append(tools, Data{"type": "function", "function": Data{"name": spec.name, "description": spec.description, "parameters": spec.schema}})
	}
	return tools
}

// blocked 为需要人工审批的工具返回拦截原因，内部调用也不会执行实际变更。
func blocked(context.Context, Scope, Data) (Data, error) {
	return Data{"blocked": true, "reason": "高风险操作必须由人工或后台审批执行"}, nil
}

// invoke 为每次尝试单独设置超时，失败后最多重试 retries 次，父上下文取消后停止尝试。
func invoke(ctx context.Context, fn handler, scope Scope, args Data, timeout time.Duration, retries int) (Data, error) {
	var err error
	for attempt := 0; attempt <= retries; attempt++ {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		call, cancel := context.WithTimeout(ctx, timeout)
		var out Data
		out, err = fn(call, scope, args)
		if errors.Is(call.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("工具调用超时(>%gs)", timeout.Seconds())
		}
		cancel()
		if err == nil {
			return out, nil
		}
		// 提交响应丢失时事务可能已经生效，重试前先用父上下文另设期限核实结果。
		if w := scope.ticket; w != nil && w.logID != 0 && ctx.Err() == nil {
			check, stop := context.WithTimeout(ctx, timeout)
			confirmed, checkErr := w.confirmed(check, scope, args)
			stop()
			if confirmed {
				return w.result, nil
			}
			if checkErr != nil {
				err = fmt.Errorf("verify ticket write: %w", checkErr)
			}
		}
	}
	return nil, err
}

// Execute 校验工具名称和调用权限，执行失败时最多重试一次并记录最终调用结果。
func (r *Registry) Execute(ctx context.Context, scope Scope, name string, args Data) (Data, error) {
	for _, tool := range r.tools {
		if tool.name != name {
			continue
		}
		if tool.highRisk && !scope.IsInternal {
			return nil, fmt.Errorf("工具 %s 为高风险操作，需人工处理，AI 不可直接执行", name)
		}
		start := time.Now()
		if name == "create_ticket" {
			// 每次执行独立分配工单号，只有本次执行的重试共享写入状态。
			scope.ticket = newTicketWrite(r.db, start)
		}
		out, err := invoke(ctx, tool.run, scope, args, r.timeout, 1)
		// 建单成功日志已随工单一起提交，避免再次写入。
		if scope.ticket != nil && err == nil {
			return out, nil
		}
		_, logErr := r.logCall(ctx, r.db, scope, name, args, out, start, err)
		if logErr != nil {
			return nil, fmt.Errorf("tool log: %w", logErr)
		}
		return out, err
	}
	return nil, fmt.Errorf("未知工具: %s", name)
}

// logWriter 抽象数据库连接池与事务共用的日志写入方法。
type logWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// logCall 通过指定连接或事务写入耗时、脱敏后的参数与结果摘要及错误信息。
func (r *Registry) logCall(ctx context.Context, db logWriter, scope Scope, name string, args, out Data, start time.Time, callErr error) (sql.Result, error) {
	status := "ok"
	var message any
	if callErr != nil {
		status = "error"
		message = r.mask(callErr.Error())
	}
	return db.ExecContext(ctx, `INSERT INTO tool_call_log
 (trace_id, tenant_id, tool_name, args_summary, result_summary, status, duration_ms, error_message, created_at)
 VALUES (?,?,?,?,?,?,?,?,?)`, scope.TraceID, scope.TenantID, name, r.summary(args, 1000), r.summary(out, 1500), status, time.Since(start).Milliseconds(), message, time.Now().UTC())
}

// summary 将数据编码为 JSON，先脱敏再按字符数截断，避免截断多字节字符。
func (r *Registry) summary(v Data, n int) string {
	if v == nil {
		v = Data{}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	s := []rune(r.mask(string(raw)))
	return string(s[:min(n, len(s))])
}

// missing 用统一的未命中结果表示参数缺失、无权访问或没有记录等业务情况。
func missing(reason string) Data { return Data{"found": false, "reason": reason} }

// str 提取字符串参数，缺失或类型不符时返回空串。
func str(v any) string { s, _ := v.(string); return s }

// iso 按原时区格式化日期和时间，省略时区标记，有小数秒时保留六位。
func iso(t time.Time) string {
	if t.Nanosecond() == 0 {
		return t.Format("2006-01-02T15:04:05")
	}
	return t.Format("2006-01-02T15:04:05.000000")
}

// New 注册查询和建单工具，高风险工具统一绑定人工审批提示。
func New(db *sql.DB, timeout time.Duration, mask func(string) string) *Registry {
	r := &Registry{db: db, timeout: timeout, mask: mask}
	r.tools = []spec{
		{"query_apikey_status", "查询应用 API Key 的状态（有效/过期/禁用）与过期时间。用于诊断 401 鉴权失败。", "apikey", json.RawMessage(`{"type": "object", "properties": {"app_id": {"type": "string", "description": "应用 ID，如 app_acme"}, "api_key_id": {"type": "string", "description": "API Key ID（可选）"}}}`), r.queryApikeyStatus, false},
		{"query_plan", "查询当前租户的套餐信息：套餐名、QPS 上限、月调用量配额、单价与超额单价。", "billing", json.RawMessage(`{"type": "object", "properties": {}}`), r.queryPlan, false},
		{"query_usage", "查询租户某月（YYYY-MM）的调用量与超额量；不传 month 则返回全部月份。", "billing", json.RawMessage(`{"type": "object", "properties": {"month": {"type": "string", "description": "月份，如 2026-06"}}}`), r.queryUsage, false},
		{"query_bill", "查询租户某月账单金额与费用构成（基础费用、超额费用）。", "billing", json.RawMessage(`{"type": "object", "properties": {"month": {"type": "string", "description": "月份，如 2026-06"}}}`), r.queryBill, false},
		{"query_call_log", "根据 request_id 查询某次 API 调用的状态码、错误码、耗时、调用时间等日志详情。", "logs", json.RawMessage(`{"type": "object", "properties": {"request_id": {"type": "string", "description": "调用请求 ID，如 req_20260615_8842"}}, "required": ["request_id"]}`), r.queryCallLog, false},
		{"query_recent_call_stats", "统计某接口近 N 分钟的调用量与各状态码分布，用于判断是否触发限流(429)。", "logs", json.RawMessage(`{"type": "object", "properties": {"endpoint": {"type": "string", "description": "接口路径，如 /v1/risk/score"}, "minutes": {"type": "integer", "description": "时间窗口（分钟），默认 60"}}}`), r.queryRecentCallStats, false},
		{"create_ticket", "当问题无法自助解决、需人工介入或用户要求人工时，创建技术支持工单，附带 AI 诊断摘要与证据。", "ticket", json.RawMessage(`{"type": "object", "properties": {"title": {"type": "string"}, "category": {"type": "string", "description": "如 API报错/套餐账单/数据质量/故障投诉"}, "priority": {"type": "string", "enum": ["P0", "P1", "P2", "P3"]}, "summary": {"type": "string"}, "related_request_ids": {"type": "array", "items": {"type": "string"}}, "related_endpoint": {"type": "string"}, "error_code": {"type": "string"}, "evidence": {"type": "string"}, "ai_diagnosis": {"type": "string"}}, "required": ["title", "category", "summary"]}`), r.createTicket, false},
		{"query_ticket", "按 ticket_id 查询工单当前状态与优先级。", "ticket", json.RawMessage(`{"type": "object", "properties": {"ticket_id": {"type": "string"}}, "required": ["ticket_id"]}`), r.queryTicket, false},
		{"reset_api_key", "重置 API Key", "high_risk", json.RawMessage(`{"type":"object","properties":{}}`), blocked, true},
		{"change_plan", "变更套餐", "high_risk", json.RawMessage(`{"type":"object","properties":{}}`), blocked, true},
		{"refund", "退款/账单调整", "high_risk", json.RawMessage(`{"type":"object","properties":{}}`), blocked, true},
	}
	return r
}
