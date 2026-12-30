package mcp

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"
)

// queryCallLog 按请求编号查询调用详情，向外部调用方返回结果前检查租户归属。
func (r *Registry) queryCallLog(ctx context.Context, s Scope, a Data) (Data, error) {
	id := str(a["request_id"])
	if id == "" {
		return missing("缺少 request_id"), nil
	}
	var tenant, app, endpoint string
	var code, key *string
	var status, latency int
	var at time.Time
	err := r.db.QueryRowContext(ctx, `SELECT l.request_id,l.tenant_id,l.app_id,l.endpoint,l.http_status,l.error_code,
 l.latency_ms,k.key_masked,l.created_at FROM api_call_log l LEFT JOIN api_key k ON l.api_key_id=k.id
 WHERE l.request_id=?`, id).Scan(&id, &tenant, &app, &endpoint, &status, &code, &latency, &key, &at)
	if err == sql.ErrNoRows {
		return missing("未找到该 request_id 的日志"), nil
	}
	if err != nil {
		return nil, err
	}
	if !s.IsInternal && s.TenantID != tenant {
		return missing("无权访问其它租户的调用日志"), nil
	}
	return Data{"found": true, "request_id": id, "app_id": app, "endpoint": endpoint, "http_status": status, "error_code": nullable(code), "latency_ms": latency, "api_key_masked": nullable(key), "called_at": iso(at)}, nil
}

// nullable 保留数据库空值，区分字段缺失和空字符串。
func nullable(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// queryRecentCallStats 按租户和可选接口统计状态码分布与限流占比，默认回溯 240 分钟。
func (r *Registry) queryRecentCallStats(ctx context.Context, s Scope, a Data) (Data, error) {
	minutes := 240
	if v, ok := a["minutes"]; ok {
		n, err := strconv.Atoi(fmt.Sprint(v))
		if err != nil {
			return nil, err
		}
		minutes = n
	}
	filter := " FROM api_call_log WHERE tenant_id=?"
	args := []any{s.TenantID}
	if endpoint := str(a["endpoint"]); endpoint != "" {
		filter += " AND endpoint=?"
		args = append(args, endpoint)
	}
	// 以最后一次 429 为基准，未发生限流时改用最近一次调用时间。
	// 仅设置统计起点，基准时刻之后的调用也计入总数。
	var anchor sql.NullTime
	if err := r.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(CASE WHEN http_status=429 THEN created_at END), MAX(created_at))`+filter, args...).Scan(&anchor); err != nil {
		return nil, err
	}
	byStatus := map[int]int{}
	if !anchor.Valid {
		return Data{"total": 0, "by_status": byStatus}, nil
	}
	since := anchor.Time.Add(-time.Duration(minutes) * time.Minute)
	rows, err := r.db.QueryContext(ctx, "SELECT http_status,COUNT(*)"+filter+" AND created_at>=? GROUP BY http_status", append(args, since)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	total := 0
	for rows.Next() {
		var code, n int
		if err = rows.Scan(&code, &n); err != nil {
			return nil, err
		}
		byStatus[code] = n
		total += n
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	ratio := rateLimitRatio(byStatus[429], total)
	return Data{"endpoint": a["endpoint"], "window_minutes": minutes, "total": total, "by_status": byStatus, "rate_limited_count": byStatus[429], "rate_limited_ratio": ratio}, nil
}

// rateLimitRatio 返回保留三位小数的限流占比，总调用量为零时返回零。
func rateLimitRatio(limited, total int) float64 {
	if total == 0 {
		return 0
	}
	// 直接舍入浮点商以匹配 Python，先放大再舍入会改变 1/80 等边界值的结果。
	ratio, _ := strconv.ParseFloat(strconv.FormatFloat(float64(limited)/float64(total), 'f', 3, 64), 64)
	return ratio
}
