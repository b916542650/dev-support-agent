package handler

import (
	"database/sql"
	"errors"
	"strings"

	"dev-support-agent/internal/memory"
	"github.com/google/uuid"
)

// genID 拼接业务前缀和 UUID 的前 12 个十六进制字符。
func genID(prefix string) string {
	return prefix + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
}

// getConversation 查询会话并校验租户权限，分别以 404 和 403 表示不存在与无权访问。
func (q *request) getConversation(id string) (memory.HTTPConversation, error) {
	c, err := q.db.Conversation(q.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		return c, fail(404, "会话不存在")
	}
	if err == nil && !q.user.CanAccess(c.TenantID) {
		return c, fail(403, "无权访问其它租户数据")
	}
	return c, err
}

// conversations 列出当前用户可见的最近会话。
func conversations(q *request) (any, error) {
	rows, err := q.db.Conversations(q.Context(), q.user)
	return object{"conversations": rows}, err
}

// conversation 返回会话详情及带有消息标识和发送时间的历史记录。
func conversation(q *request) (any, error) {
	c, err := q.getConversation(q.PathValue("conv_id"))
	if err != nil {
		return nil, err
	}
	msgs, err := q.db.Messages(q.Context(), c.ID, true)
	return object{"conversation": c, "messages": msgs}, err
}

// customerMessage 向已有会话追加脱敏后的客户留言，不触发自动答复。
func customerMessage(q *request) (any, error) {
	c, err := q.getConversation(q.PathValue("conv_id"))
	if err != nil {
		return nil, err
	}
	if q.mask == nil {
		return nil, unavailable
	}
	id := genID("msg")
	err = q.db.CustomerMessage(q.Context(), id, c.ID, q.mask(q.field("content")))
	return object{"ok": true, "message_id": id}, err
}
