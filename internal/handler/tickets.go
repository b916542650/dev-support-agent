package handler

import (
	"database/sql"
	"errors"
	"fmt"

	"dev-support-agent/internal/memory"
)

// tickets 列出当前用户可见的最近工单。
func tickets(q *request) (any, error) {
	rows, err := q.db.Tickets(q.Context(), q.user, memory.TicketFilter{}, false)
	return object{"tickets": rows}, err
}

// workbenchTickets 按工作台提供的租户、状态、优先级、错误码和分类筛选工单。
func workbenchTickets(q *request) (any, error) {
	f := memory.TicketFilter{
		TenantID: q.query("tenant_id"), Status: q.query("status"), Priority: q.query("priority"),
		ErrorCode: q.query("error_code"), Category: q.query("category"),
	}
	rows, err := q.db.Tickets(q.Context(), q.user, f, true)
	return object{"tickets": rows}, err
}

// getTicket 按路径中的工单号查询详情，并校验所属租户的访问权限。
func (q *request) getTicket() (memory.HTTPTicket, error) {
	t, err := q.db.Ticket(q.Context(), q.PathValue("ticket_id"))
	if errors.Is(err, sql.ErrNoRows) {
		return t, fail(404, "工单不存在")
	}
	if err == nil && !q.user.CanAccess(t.TenantID) {
		return t, fail(403, "无权访问其它租户数据")
	}
	return t, err
}

// ticketFields 提取客户侧与工作台共用的工单字段。
func ticketFields(t memory.HTTPTicket) object {
	return object{
		"ticket_id": t.ID, "title": t.Title, "category": t.Category, "priority": t.Priority,
		"status": t.Status, "summary": t.Summary, "related_request_ids": t.RequestIDs,
		"error_code": t.ErrorCode, "ai_diagnosis": t.Diagnosis, "evidence": t.Evidence,
		"assignee": t.Assignee, "conversation_id": t.ConversationID,
	}
}

// ticket 返回工单详情，补充关联接口和创建时间。
func ticket(q *request) (any, error) {
	t, err := q.getTicket()
	if err != nil {
		return nil, err
	}
	item := ticketFields(t)
	item["related_endpoint"] = t.RelatedEndpoint
	item["created_at"] = t.CreatedAt
	return item, nil
}

// workbenchTicket 返回带租户标识的工单及关联会话消息。
func workbenchTicket(q *request) (any, error) {
	t, err := q.getTicket()
	if err != nil {
		return nil, err
	}
	item := ticketFields(t)
	item["tenant_id"] = t.TenantID
	msgs := []memory.HTTPMessage{}
	if t.ConversationID != nil && *t.ConversationID != "" {
		msgs, err = q.db.Messages(q.Context(), *t.ConversationID, false)
	}
	return object{"ticket": item, "conversation_messages": msgs}, err
}

// optional 读取可选字符串，区分显式空串与缺失或为 null 的字段。
func (q *request) optional(key string) *string {
	if v, ok := q.body[key].(string); ok {
		return &v
	}
	return nil
}

// updateTicket 校验工单状态，更新处理人和状态并记录操作详情。
func updateTicket(q *request) (any, error) {
	t, err := q.getTicket()
	if err != nil {
		return nil, err
	}
	status := q.field("status")
	switch status {
	case "":
	case "new", "processing", "waiting_customer", "resolved", "closed", "escalated":
		t.Status = status
	default:
		return nil, fail(400, "非法状态: "+status)
	}
	assignee := q.optional("assignee")
	if assignee != nil {
		t.Assignee = assignee
	}
	// 审计详情沿用 Python 的文本格式，未传值的字段写作 None。
	value := func(key string) string {
		if p := q.optional(key); p != nil {
			return *p
		}
		return "None"
	}
	id := q.PathValue("ticket_id")
	detail := fmt.Sprintf("ticket=%s status=%s assignee=%s note=%s", id, value("status"), value("assignee"), value("note"))
	err = q.db.UpdateTicket(q.Context(), t, q.user.ID, status, assignee, detail)
	return object{"ok": true, "ticket_id": id, "status": t.Status, "assignee": t.Assignee}, err
}

// feedback 校验会话访问权限并登记反馈，申请人工支持时返回新工单号。
func feedback(q *request) (any, error) {
	c, err := q.getConversation(q.field("conversation_id"))
	if err != nil {
		return nil, err
	}
	tk, err := q.db.Feedback(q.Context(), c, q.user, q.optional("message_id"), q.field("type"))
	return object{"ok": true, "ticket_id": nullString(tk)}, err
}
