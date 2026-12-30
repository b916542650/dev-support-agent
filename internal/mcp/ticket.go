package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// ticketWrite 保存一次建单及其重试共用的写入状态。
// 工单号的随机部分仅有 24 比特，确认提交时还需核对同一事务产生的日志主键。
type ticketWrite struct {
	db     *sql.DB   // 提交结果不明时用此连接池回查工单及日志
	id     string    // 同一次工具调用重试时沿用的工单号
	start  time.Time // 计算包含重试在内的调用耗时
	logID  int64     // 事务内分配的成功日志主键
	result Data      // 确认提交成功后可直接返回的结果
}

// newTicketWrite 为一次独立调用生成兼容既有格式的工单号，重试期间保持不变。
func newTicketWrite(db *sql.DB, start time.Time) *ticketWrite {
	return &ticketWrite{db: db, id: "tk_20260615_" + uuid.NewString()[:6], start: start}
}

// confirmed 联合核对工单归属和本次调用的成功日志，避免将同号旧工单误判为已提交。
func (w *ticketWrite) confirmed(ctx context.Context, s Scope, a Data) (bool, error) {
	var ok bool
	err := w.db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM ticket t JOIN tool_call_log l ON l.tenant_id=t.tenant_id
 WHERE t.ticket_id=? AND t.tenant_id=? AND t.user_id=? AND t.conversation_id <=> ?
 AND l.id=? AND l.trace_id=? AND l.tool_name='create_ticket' AND l.status='ok'
 )`, w.id, s.TenantID, str(a["user_id"]), a["conversation_id"], w.logID, s.TraceID).Scan(&ok)
	return ok, err
}

// createTicket 在同一事务中写入工单和成功日志，任何一条写入失败都会回滚。
func (r *Registry) createTicket(ctx context.Context, s Scope, a Data) (Data, error) {
	w := s.ticket
	value := func(k string, d any) any {
		if v, ok := a[k]; ok {
			return v
		}
		return d
	}
	priority := value("priority", "P2")
	related, err := json.Marshal(value("related_request_ids", []string{}))
	if err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	_, err = tx.ExecContext(ctx, `INSERT INTO ticket
 (ticket_id,tenant_id,user_id,category,priority,status,title,summary,related_request_ids,
 related_endpoint,error_code,evidence,ai_diagnosis,conversation_id,created_at,updated_at)
 VALUES(?,?,?,?,?,'new',?,?,?,?,?,?,?,?,?,?)`, w.id, s.TenantID, str(a["user_id"]), value("category", "其它"), priority, value("title", "技术支持工单"), str(a["summary"]), string(related), a["related_endpoint"], a["error_code"], str(a["evidence"]), str(a["ai_diagnosis"]), a["conversation_id"], now, now)
	if err != nil {
		return nil, err
	}
	out := Data{"ticket_id": w.id, "status": "new", "priority": priority}
	log, err := r.logCall(ctx, tx, s, "create_ticket", a, out, w.start, nil)
	if err != nil {
		return nil, err
	}
	logID, err := log.LastInsertId()
	if err != nil {
		return nil, err
	}
	// 提交前保存核验依据和返回值，便于提交响应丢失后恢复结果。
	w.logID, w.result = logID, out
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// queryTicket 按工单号查询状态、优先级与标题，外部调用只能读取本租户工单。
func (r *Registry) queryTicket(ctx context.Context, s Scope, a Data) (Data, error) {
	var id, tenant, status, priority, title string
	err := r.db.QueryRowContext(ctx, `SELECT ticket_id,tenant_id,status,priority,title FROM ticket WHERE ticket_id=?`, a["ticket_id"]).Scan(&id, &tenant, &status, &priority, &title)
	if err == sql.ErrNoRows {
		return Data{"found": false}, nil
	}
	if err != nil {
		return nil, err
	}
	if !s.IsInternal && tenant != s.TenantID {
		return missing("无权访问"), nil
	}
	return Data{"found": true, "ticket_id": id, "status": status, "priority": priority, "title": title}, nil
}
