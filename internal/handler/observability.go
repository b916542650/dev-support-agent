package handler

import (
	"database/sql"
	"errors"
	"math"
	"strconv"
	"strings"

	"dev-support-agent/internal/memory"
)

// traces 按会话、租户、请求和工单筛选调用链，默认最多返回 20 条。
func traces(q *request) (any, error) {
	limit := 20
	if q.URL.Query().Has("limit") {
		raw := q.query("limit")
		value := strings.TrimSpace(raw)
		// 兼容小数部分全为零的整数写法，例如 20.0。
		if whole, frac, ok := strings.Cut(value, "."); ok && frac != "" && strings.Trim(frac, "0") == "" {
			value = whole
		}
		n, err := strconv.Atoi(value)
		// 存储层会按数量的十倍取样，先排除乘法溢出。
		if err != nil || n > math.MaxInt/10 || n < math.MinInt/10 {
			return nil, fail(422, []object{validation("int_parsing", "Input should be a valid integer, unable to parse string as an integer", raw, "query", "limit")})
		}
		limit = n
	}
	result, err := q.db.Traces(q.Context(), memory.TraceFilter{ConversationID: q.query("conversation_id"), TenantID: q.query("tenant_id"), RequestID: q.query("request_id"), TicketID: q.query("ticket_id"), Limit: limit})
	return object{"traces": result}, err
}

// trace 查询单条调用链的执行步骤和工具调用，找不到时返回 404。
func trace(q *request) (any, error) {
	result, err := q.db.Trace(q.Context(), q.PathValue("trace_id"))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fail(404, "未找到该 trace")
	}
	return result, err
}

// metrics 读取会话、工单和各租户的用量统计。
func metrics(q *request) (any, error) { return q.db.Metrics(q.Context()) }

// evaluate 调用已配置的评测服务并返回本次结果。
func evaluate(q *request) (any, error) {
	if q.eval == nil {
		return nil, unavailable
	}
	return q.eval(q.Context())
}
