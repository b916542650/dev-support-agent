package handler

import (
	"strings"

	"dev-support-agent/internal/model"
)

// suggestReply 根据最近八条消息起草回复，脱敏后仅供客服预览。
func suggestReply(q *request) (any, error) {
	c, err := q.getConversation(q.PathValue("conv_id"))
	if err != nil {
		return nil, err
	}
	msgs, err := q.db.Messages(q.Context(), c.ID, false)
	if err != nil {
		return nil, err
	}
	lines := make([]string, 0, 8)
	for _, m := range msgs[max(0, len(msgs)-8):] {
		name := "助手"
		if m.Role == "user" {
			name = "客户"
		}
		lines = append(lines, name+": "+m.Content)
	}
	if len(lines) == 0 {
		lines = append(lines, "（暂无对话内容）")
	}
	if q.chat == nil || q.mask == nil {
		return nil, unavailable
	}
	text, _, err := q.chat(q.Context(), "summarize", []model.Message{
		{Role: "system", Content: "你是资深技术支持。基于会话上下文，为客服起草一段专业、礼貌、可直接发送给客户的回复话术，给出明确结论与下一步。只输出话术正文。"},
		{Role: "user", Content: strings.Join(lines, "\n")},
	}, 0.3)
	if err != nil {
		return nil, err
	}
	return object{"suggestion": q.mask(strings.TrimSpace(text))}, nil
}

// humanReply 保存脱敏后的人工回复，并将会话标记为人工接管。
func humanReply(q *request) (any, error) {
	c, err := q.getConversation(q.PathValue("conv_id"))
	if err != nil {
		return nil, err
	}
	if q.mask == nil {
		return nil, unavailable
	}
	id := genID("msg")
	err = q.db.HumanAction(q.Context(), c, q.user, id, q.mask(q.field("content")))
	return object{"ok": true, "message_id": id}, err
}

// takeover 由当前内部用户接管会话，不追加回复消息。
func takeover(q *request) (any, error) {
	c, err := q.getConversation(q.PathValue("conv_id"))
	if err != nil {
		return nil, err
	}
	err = q.db.HumanAction(q.Context(), c, q.user, "", "")
	return object{"ok": true, "conversation_id": c.ID, "assignee": q.user.ID}, err
}
