package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"time"
)

// TraceFilter 指定调用链列表的筛选条件和返回数量上限。
type TraceFilter struct {
	// 仅组合非空条件，指定多个条件时需同时满足。
	ConversationID, TenantID, RequestID, TicketID string
	Limit                                         int // 去重后最多返回的调用链数量
}

// Traces 从最近的执行步骤中按调用链标识去重，保留每条调用链的最新记录。
func (s HTTPStore) Traces(ctx context.Context, f TraceFilter) ([]httpObject, error) {
	stmt := "SELECT trace_id,conversation_id,tenant_id,created_at FROM agent_trace WHERE 1=1"
	var args []any
	if f.ConversationID != "" {
		stmt += " AND conversation_id=?"
		args = append(args, f.ConversationID)
	}
	if f.TenantID != "" {
		stmt += " AND tenant_id=?"
		args = append(args, f.TenantID)
	}
	// 请求标识在工具参数摘要中匹配，工单则通过关联会话定位调用链。
	if f.RequestID != "" {
		stmt += " AND trace_id IN (SELECT trace_id FROM tool_call_log WHERE args_summary LIKE ?)"
		args = append(args, "%"+f.RequestID+"%")
	}
	if f.TicketID != "" {
		stmt += " AND conversation_id IN (SELECT conversation_id FROM ticket WHERE ticket_id=?)"
		args = append(args, f.TicketID)
	}
	// 沿用原接口的取样范围，先读取上限十倍的步骤再去重，结果可能少于上限。
	rows, err := s.DB.QueryContext(ctx, stmt+" ORDER BY id DESC LIMIT ?", append(args, f.Limit*10)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]httpObject, 0)
	seen := map[string]bool{}
	for rows.Next() {
		var traceID, tenant string
		var conv *string
		var t time.Time
		if err := rows.Scan(&traceID, &conv, &tenant, &t); err != nil {
			return nil, err
		}
		if seen[traceID] {
			continue
		}
		seen[traceID] = true
		result = append(result, httpObject{"trace_id": traceID, "conversation_id": conv, "tenant_id": tenant, "created_at": isoDate(t)})
		if len(result) >= f.Limit {
			break
		}
	}
	return result, rows.Err()
}

// Trace 按执行顺序汇总调用链步骤、耗时和用量，并附上工具调用明细。
func (s HTTPStore) Trace(ctx context.Context, id string) (httpObject, error) {
	var tenant string
	var conv *string
	var totalMS, totalTokens int
	steps, err := httpRows(ctx, s.DB, `SELECT conversation_id,tenant_id,step_order,agent_name,status,duration_ms,
 token_usage,input_summary,output_summary,hit_docs,error_message FROM agent_trace WHERE trace_id=? ORDER BY step_order`, []any{id}, func(rows *sql.Rows) (httpObject, error) {
		var c, msg *string
		var t, name, status, input, output string
		var order, ms, tokens int
		var docs []byte
		err := rows.Scan(&c, &t, &order, &name, &status, &ms, &tokens, &input, &output, &docs, &msg)
		if tenant == "" {
			tenant = t
			conv = c
		}
		// 总耗时只汇总执行步骤，避免重复计入步骤内的工具调用。
		totalMS += ms
		totalTokens += tokens
		return httpObject{"step_order": order, "agent_name": name, "status": status, "duration_ms": ms, "token_usage": tokens, "input_summary": input, "output_summary": output, "hit_docs": json.RawMessage(docs), "error_message": msg}, err
	})
	if err != nil {
		return nil, err
	}
	if len(steps) == 0 {
		return nil, sql.ErrNoRows
	}
	calls, err := httpRows(ctx, s.DB, `SELECT tool_name,status,duration_ms,args_summary,result_summary,error_message
 FROM tool_call_log WHERE trace_id=? ORDER BY id`, []any{id}, func(rows *sql.Rows) (httpObject, error) {
		var name, status, args, result string
		var ms int
		var msg *string
		err := rows.Scan(&name, &status, &ms, &args, &result, &msg)
		return httpObject{"tool_name": name, "status": status, "duration_ms": ms, "args_summary": args, "result_summary": result, "error_message": msg}, err
	})
	if err != nil {
		return nil, err
	}
	return httpObject{"trace_id": id, "tenant_id": tenant, "conversation_id": conv, "total_duration_ms": totalMS, "total_tokens": totalTokens, "steps": steps, "tool_calls": calls}, nil
}

// distribution 将分组计数转换为映射，空值和空串统一使用 unknown 作为键。
func (s HTTPStore) distribution(ctx context.Context, stmt string) (map[string]int, error) {
	rows, err := s.DB.QueryContext(ctx, stmt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var name sql.NullString
		var n int
		if err := rows.Scan(&name, &n); err != nil {
			return nil, err
		}
		k := name.String
		if k == "" {
			k = "unknown"
		}
		out[k] = n
	}
	return out, rows.Err()
}

// Metrics 汇总会话解决率、人工接管量、意图与工单分布以及各租户的模型用量。
func (s HTTPStore) Metrics(ctx context.Context) (httpObject, error) {
	var total, resolved, transferred int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(resolved_by_ai IS TRUE),0),
 COALESCE(SUM(transferred_to_human IS TRUE),0) FROM conversation`).Scan(&total, &resolved, &transferred)
	if err != nil {
		return nil, err
	}
	var rate float64
	if total > 0 {
		// 直接将浮点比值舍入到三位小数，保持与 Python 的 round 结果一致。
		rate, _ = strconv.ParseFloat(strconv.FormatFloat(float64(resolved)/float64(total), 'f', 3, 64), 64)
	}
	intents, err := s.distribution(ctx, "SELECT latest_intent,COUNT(*) FROM conversation GROUP BY latest_intent")
	if err != nil {
		return nil, err
	}
	statuses, err := s.distribution(ctx, "SELECT status,COUNT(*) FROM ticket GROUP BY status")
	if err != nil {
		return nil, err
	}
	priorities, err := s.distribution(ctx, "SELECT priority,COUNT(*) FROM ticket GROUP BY priority")
	if err != nil {
		return nil, err
	}
	costs, err := httpRows(ctx, s.DB, "SELECT tenant_id,COUNT(*),SUM(total_tokens) FROM token_usage GROUP BY tenant_id", nil, func(rows *sql.Rows) (httpObject, error) {
		var tenant string
		var turns, tokens int
		err := rows.Scan(&tenant, &turns, &tokens)
		return httpObject{"tenant_id": tenant, "turns": turns, "total_tokens": tokens}, err
	})
	if err != nil {
		return nil, err
	}
	return httpObject{"conversations": httpObject{"total": total, "resolved_by_ai": resolved, "transferred_to_human": transferred, "ai_resolution_rate": rate},
		"intent_distribution": intents, "tickets": httpObject{"by_status": statuses, "by_priority": priorities}, "token_cost_by_tenant": costs}, nil
}
