package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
)

// queryPlan 查询当前租户的套餐限额、月配额和计费单价。
func (r *Registry) queryPlan(ctx context.Context, s Scope, _ Data) (Data, error) {
	var name string
	var qps, quota int
	var price, overage float64
	err := r.db.QueryRowContext(ctx, `SELECT p.name,p.qps_limit,p.monthly_quota,p.price_per_call,p.overage_price_per_call
 FROM tenant t JOIN plan p ON t.plan_id=p.id WHERE t.id=?`, s.TenantID).Scan(&name, &qps, &quota, &price, &overage)
	if err == sql.ErrNoRows {
		return missing("未找到套餐信息"), nil
	}
	if err != nil {
		return nil, err
	}
	return Data{"found": true, "plan_name": name, "qps_limit": qps, "monthly_quota": quota, "price_per_call": price, "overage_price_per_call": overage}, nil
}

// monthly 在租户查询上追加可选的月份过滤，按月份升序返回结果，由调用方关闭结果集。
func (r *Registry) monthly(ctx context.Context, s Scope, a Data, query string) (*sql.Rows, error) {
	params := []any{s.TenantID}
	if m := str(a["month"]); m != "" {
		query += " AND month=?"
		params = append(params, m)
	}
	return r.db.QueryContext(ctx, query+" ORDER BY month", params...)
}

// queryUsage 返回当前租户各月的调用总量和超额量。
func (r *Registry) queryUsage(ctx context.Context, s Scope, a Data) (Data, error) {
	rows, err := r.monthly(ctx, s, a, "SELECT month,call_count,overage_count FROM usage_record WHERE tenant_id=?")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var usage []Data
	for rows.Next() {
		var month string
		var count, overage int
		if err = rows.Scan(&month, &count, &overage); err != nil {
			return nil, err
		}
		usage = append(usage, Data{"month": month, "call_count": count, "overage_count": overage})
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(usage) == 0 {
		return missing("未找到用量记录"), nil
	}
	return Data{"found": true, "usage": usage}, nil
}

// queryBill 读取当前租户的账单，将 JSON 费用明细解析为结构化数据。
func (r *Registry) queryBill(ctx context.Context, s Scope, a Data) (Data, error) {
	rows, err := r.monthly(ctx, s, a, "SELECT month,amount,status,items FROM invoice WHERE tenant_id=?")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bills []Data
	for rows.Next() {
		var month, status string
		var amount float64
		var raw []byte
		var items any
		if err = rows.Scan(&month, &amount, &status, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		bills = append(bills, Data{"month": month, "amount": amount, "status": status, "items": items})
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(bills) == 0 {
		return missing("未找到账单"), nil
	}
	return Data{"found": true, "bills": bills}, nil
}
