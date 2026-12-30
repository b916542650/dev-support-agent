package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"dev-support-agent/internal/auth"
)

// HTTPConversation 保存会话归属、处理状态和最近一次反馈。
type HTTPConversation struct {
	ID           string  `json:"id"`                   // 关联历史消息和调用链的会话标识
	TenantID     string  `json:"tenant_id"`            // 校验会话访问权限时使用的归属租户
	Status       string  `json:"status"`               // 会话处理状态，是否转人工由独立字段记录
	LatestIntent *string `json:"latest_intent"`        // 最近识别出的意图，尚无结果时为 nil
	Human        bool    `json:"transferred_to_human"` // 已转人工时，客户后续发言不再触发自动答复
	Satisfaction *string `json:"satisfaction"`         // 用户提交的满意度评价，未评价时为 nil
	UpdatedAt    string  `json:"updated_at,omitempty"` // 仅会话列表返回更新时间
}

// conversationFields 固定会话列表与详情共用的查询列顺序。
const conversationFields = "id,tenant_id,status,latest_intent,transferred_to_human,satisfaction"

// Conversation 按标识查询单个会话，调用方负责校验租户权限。
func (s HTTPStore) Conversation(ctx context.Context, id string) (HTTPConversation, error) {
	var c HTTPConversation
	err := s.DB.QueryRowContext(ctx, "SELECT "+conversationFields+" FROM conversation WHERE id=?", id).Scan(&c.ID, &c.TenantID, &c.Status, &c.LatestIntent, &c.Human, &c.Satisfaction)
	return c, err
}

// Conversations 按更新时间倒序返回最多 50 个会话，非内部用户仅能列出本租户本人的会话。
func (s HTTPStore) Conversations(ctx context.Context, u auth.User) ([]HTTPConversation, error) {
	stmt := "SELECT " + conversationFields + ",updated_at FROM conversation"
	var args []any
	if !u.Internal() {
		stmt += " WHERE tenant_id=? AND user_id=?"
		args = []any{u.TenantID, u.ID}
	}
	return httpRows(ctx, s.DB, stmt+" ORDER BY updated_at DESC LIMIT 50", args, func(rows *sql.Rows) (HTTPConversation, error) {
		var c HTTPConversation
		var updated time.Time
		err := rows.Scan(&c.ID, &c.TenantID, &c.Status, &c.LatestIntent, &c.Human, &c.Satisfaction, &updated)
		c.UpdatedAt = isoDate(updated)
		return c, err
	})
}

// NewConversation 为当前用户创建处于活跃状态的网页会话。
func (s HTTPStore) NewConversation(ctx context.Context, id string, u auth.User) error {
	now := time.Now().UTC()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO conversation
 (id,tenant_id,user_id,channel,status,collected_entities,resolved_by_ai,transferred_to_human,created_at,updated_at)
 VALUES (?,?,?,'web','active','{}',false,false,?,?)`, id, u.TenantID, u.ID, now, now)
	return err
}

// HTTPMessage 表示会话详情或工作台中展示的一条消息。
type HTTPMessage struct {
	ID        string          `json:"id,omitempty"`         // 消息标识，响应未提供时省略
	Role      string          `json:"role"`                 // 人工客服的回复也使用助手角色，来源由元数据区分
	Content   string          `json:"content"`              // 会话中显示的消息正文
	Meta      json.RawMessage `json:"meta"`                 // 保留引用、调用链或人工回复来源等原始 JSON 数据
	CreatedAt string          `json:"created_at,omitempty"` // 按接口约定格式化的消息创建时间
}

// Messages 按发送时间读取消息，工作台精简格式省略消息标识和时间。
func (s HTTPStore) Messages(ctx context.Context, id string, withDates bool) ([]HTTPMessage, error) {
	return httpRows(ctx, s.DB, "SELECT id,role,content,meta,created_at FROM message WHERE conversation_id=? ORDER BY created_at", []any{id}, func(rows *sql.Rows) (HTTPMessage, error) {
		var m HTTPMessage
		var t time.Time
		var meta []byte
		err := rows.Scan(&m.ID, &m.Role, &m.Content, &meta, &t)
		m.Meta = meta
		if withDates {
			m.CreatedAt = isoDate(t)
		} else {
			m.ID = ""
		}
		return m, err
	})
}

// insertMessage 统一客户、助手和人工回复写入消息表时的列顺序。
const insertMessage = "INSERT INTO message (id,conversation_id,role,content,meta,created_at) VALUES (?,?,?,?,?,?)"

// CustomerMessage 单独保存客户发言，使后续生成失败时仍能查询原始消息。
func (s HTTPStore) CustomerMessage(ctx context.Context, id, conv, body string) error {
	_, err := s.DB.ExecContext(ctx, insertMessage, id, conv, "user", body, "{}", time.Now().UTC())
	return err
}

// AssistantMessage 在同一事务中保存助手答复并同步会话意图和人工接管标记。
func (s HTTPStore) AssistantMessage(ctx context.Context, id string, c HTTPConversation, body string, meta httpObject) error {
	encoded, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		if _, err := tx.ExecContext(ctx, insertMessage, id, c.ID, "assistant", body, encoded, now); err != nil {
			return err
		}
		// 仅在意图或接管状态变化时刷新时间。用 OR 保留生成期间并发写入的人工接管标记。
		_, err := tx.ExecContext(ctx, `UPDATE conversation SET latest_intent=?,
 transferred_to_human=(transferred_to_human OR ?),updated_at=?
 WHERE id=? AND (NOT (latest_intent <=> ?) OR (transferred_to_human=false AND ?))`,
			meta["intent"], meta["need_human"], now, c.ID, meta["intent"], meta["need_human"])
		return err
	})
}

// markHuman 仅在首次接管时设置人工标记并刷新会话更新时间。
func markHuman(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, "UPDATE conversation SET transferred_to_human=true,updated_at=? WHERE id=? AND transferred_to_human=false", time.Now().UTC(), id)
	return err
}

// HumanAction 在同一事务中完成可选的人工回复、会话接管和审计记录。
func (s HTTPStore) HumanAction(ctx context.Context, c HTTPConversation, u auth.User, msgID, content string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		action := "takeover"
		// 仅接管时消息标识为空，人工回复则以助手身份写入并注明实际操作人。
		if msgID != "" {
			action = "human_reply"
			meta, err := json.Marshal(httpObject{"by": "human", "agent_id": u.ID, "agent_name": u.DisplayName})
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, insertMessage, msgID, c.ID, "assistant", content, meta, time.Now().UTC()); err != nil {
				return err
			}
		}
		if err := markHuman(ctx, tx, c.ID); err != nil {
			return err
		}
		return audit(ctx, tx, c.TenantID, u.ID, action, "conversation="+c.ID)
	})
}
