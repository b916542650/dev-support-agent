package mcp

import (
	"context"
	"database/sql"
	"time"
)

// queryApikeyStatus 优先按密钥编号查询，未提供时按应用编号查询，返回脱敏密钥、状态和到期信息。
func (r *Registry) queryApikeyStatus(ctx context.Context, s Scope, a Data) (Data, error) {
	field, id := "id", str(a["api_key_id"])
	if id == "" {
		field, id = "app_id", str(a["app_id"])
	}
	if id == "" {
		return missing("需提供 api_key_id 或 app_id"), nil
	}
	// 列名只取上方两个固定值，查询参数与外部调用的租户条件均使用占位符。
	q := "SELECT key_masked,status,expire_at FROM api_key WHERE " + field + "=?"
	args := []any{id}
	if !s.IsInternal {
		q += " AND tenant_id=?"
		args = append(args, s.TenantID)
	}
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []Data
	for rows.Next() {
		var masked, status string
		var expiration sql.NullTime
		if err = rows.Scan(&masked, &status, &expiration); err != nil {
			return nil, err
		}
		var date any
		if expiration.Valid {
			date = iso(expiration.Time)
		}
		keys = append(keys, Data{"api_key_masked": masked, "status": status, "expire_at": date, "expired": expiredAtDemoDate(expiration)})
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return missing("未找到对应 API Key 或无权访问"), nil
	}
	return Data{"found": true, "keys": keys}, nil
}

// expiredAtDemoDate 在到期时间所属时区以 2026 年 6 月 15 日零点为界，仅早于该时刻才算过期。
func expiredAtDemoDate(expiration sql.NullTime) bool {
	return expiration.Valid && expiration.Time.Before(time.Date(2026, 6, 15, 0, 0, 0, 0, expiration.Time.Location()))
}
