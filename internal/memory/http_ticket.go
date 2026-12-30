package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"dev-support-agent/internal/auth"
	"github.com/google/uuid"
)

// TicketFilter 定义工作台可选的工单筛选条件，空串表示忽略该条件。
type TicketFilter struct{ TenantID, Status, Priority, ErrorCode, Category string }

// Tickets 按创建时间倒序列出工单，工作台最多返回 100 条，普通列表最多返回 50 条。
func (s HTTPStore) Tickets(ctx context.Context, u auth.User, f TicketFilter, workbench bool) ([]httpObject, error) {
	stmt := "SELECT ticket_id,title,category,priority,status,error_code,created_at,tenant_id,assignee FROM ticket"
	var where []string
	var args []any
	// 租户限制独立于可选筛选条件，即使客户的租户标识为空也必须带上该限制。
	if !u.Internal() {
		where = append(where, "tenant_id=?")
		args = append(args, u.TenantID)
	}
	for _, filter := range []struct{ key, val string }{
		{"tenant_id", f.TenantID}, {"status", f.Status}, {"priority", f.Priority},
		{"error_code", f.ErrorCode}, {"category", f.Category},
	} {
		if filter.val != "" {
			where = append(where, filter.key+"=?")
			args = append(args, filter.val)
		}
	}
	if len(where) > 0 {
		stmt += " WHERE " + strings.Join(where, " AND ")
	}
	stmt += " ORDER BY created_at DESC"
	if workbench {
		stmt += " LIMIT 100"
	} else {
		stmt += " LIMIT 50"
	}
	return httpRows(ctx, s.DB, stmt, args, func(rows *sql.Rows) (httpObject, error) {
		var id, title, category, priority, status, tenant string
		var code, assignee *string
		var created time.Time
		err := rows.Scan(&id, &title, &category, &priority, &status, &code, &created, &tenant, &assignee)
		item := httpObject{"ticket_id": id, "title": title, "category": category, "priority": priority, "status": status, "error_code": code, "created_at": isoDate(created)}
		if workbench {
			item["tenant_id"] = tenant
			item["assignee"] = assignee
		}
		return item, err
	})
}

// HTTPTicket 保存工单详情及关联会话、请求和接口信息。
type HTTPTicket struct {
	// 工单基本信息和诊断内容，创建时间已转换为接口使用的字符串。
	ID, TenantID, Title, Category, Priority, Status, Summary, Diagnosis, Evidence, CreatedAt string
	// 可空关联字段，保留数据库中缺失值与空字符串的区别。
	ErrorCode, Assignee, ConversationID, RelatedEndpoint *string
	// 关联请求标识的原始 JSON 数组。
	RequestIDs json.RawMessage
}

// Ticket 按工单号读取详情，由调用方校验所属租户的访问权限。
func (s HTTPStore) Ticket(ctx context.Context, id string) (HTTPTicket, error) {
	var t HTTPTicket
	var created time.Time
	var ids []byte
	err := s.DB.QueryRowContext(ctx, `SELECT ticket_id,tenant_id,title,category,priority,status,summary,
 ai_diagnosis,evidence,created_at,error_code,assignee,conversation_id,related_endpoint,related_request_ids
 FROM ticket WHERE ticket_id=?`, id).Scan(&t.ID, &t.TenantID, &t.Title, &t.Category, &t.Priority, &t.Status, &t.Summary, &t.Diagnosis, &t.Evidence, &created, &t.ErrorCode, &t.Assignee, &t.ConversationID, &t.RelatedEndpoint, &ids)
	t.CreatedAt = isoDate(created)
	t.RequestIDs = ids
	return t, err
}

// UpdateTicket 在同一事务中更新工单并写入操作审计记录。
func (s HTTPStore) UpdateTicket(ctx context.Context, t HTTPTicket, actor string, status string, assignee *string, detail string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		// 空状态和未提供的处理人沿用原值，显式传入空串则清空处理人。
		_, err := tx.ExecContext(ctx, `UPDATE ticket SET status=COALESCE(NULLIF(?,''),status),
 assignee=COALESCE(?,assignee),updated_at=? WHERE ticket_id=?`, status, assignee, time.Now().UTC(), t.ID)
		if err != nil {
			return err
		}
		return audit(ctx, tx, t.TenantID, actor, "update_ticket", detail)
	})
}

// Feedback 保存反馈并同步会话解决状态，申请人工支持时在同一事务内接管会话并创建工单。
func (s HTTPStore) Feedback(ctx context.Context, c HTTPConversation, u auth.User, msgID *string, kind string) (string, error) {
	var ticketID string
	err := s.write(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		_, err := tx.ExecContext(ctx, "INSERT INTO feedback (conversation_id,message_id,tenant_id,type,created_at) VALUES (?,?,?,?,?)", c.ID, msgID, c.TenantID, kind, now)
		if err != nil {
			return err
		}
		switch kind {
		case "resolved", "unresolved":
			// 重复提交相同评价时仍记录反馈，仅在会话状态变化时刷新更新时间。
			resolved := kind == "resolved"
			_, err = tx.ExecContext(ctx, `UPDATE conversation SET satisfaction=?,resolved_by_ai=?,updated_at=?
 WHERE id=? AND (NOT (satisfaction <=> ?) OR resolved_by_ai<>?)`, kind, resolved, now, c.ID, kind, resolved)
		case "need_human":
			if err = markHuman(ctx, tx, c.ID); err != nil {
				return err
			}
			// 优先用最近一条客户留言的前 60 个字符作标题，没有留言时使用默认标题。
			var title string
			err = tx.QueryRowContext(ctx, "SELECT LEFT(content,60) FROM message WHERE conversation_id=? AND role='user' ORDER BY created_at DESC LIMIT 1", c.ID).Scan(&title)
			if err == sql.ErrNoRows {
				title = "用户请求人工支持"
			} else if err != nil {
				return err
			}
			ticketID = "tk_20260615_" + uuid.NewString()[:6]
			_, err = tx.ExecContext(ctx, `INSERT INTO ticket
 (ticket_id,tenant_id,user_id,category,priority,status,title,summary,related_request_ids,evidence,ai_diagnosis,conversation_id,created_at,updated_at)
 VALUES (?,?,?,'人工支持','P2','new',?,?,'[]','','用户在会话中主动请求人工支持',?,?,?)`, ticketID, c.TenantID, u.ID, title, title, c.ID, now, now)
		}
		return err
	})
	return ticketID, err
}
