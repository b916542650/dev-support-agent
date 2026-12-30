package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"dev-support-agent/internal/memory"
	"dev-support-agent/internal/model"
)

// conversationForChat 复用有权访问的会话，标识缺失、查无记录或无权访问时在当前租户新建会话。
func (q *request) conversationForChat() (memory.HTTPConversation, error) {
	if id := q.field("conversation_id"); id != "" {
		c, err := q.db.Conversation(q.Context(), id)
		if err == nil && q.user.CanAccess(c.TenantID) {
			return c, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return c, err
		}
	}
	c := memory.HTTPConversation{ID: genID("conv"), TenantID: q.user.TenantID, Status: "active"}
	return c, q.db.NewConversation(q.Context(), c.ID, q.user)
}

// nullString 将空串映射为 JSON 的 null，保留非空字符串。
func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// chatMessage 先保存客户消息，再根据接管状态返回人工提示或生成并保存助手答复。
func chatMessage(q *request) (any, error) {
	c, err := q.conversationForChat()
	if err != nil {
		return nil, err
	}
	ctx := q.Context()
	id, body := genID("msg"), q.field("message")
	if err := q.db.CustomerMessage(ctx, id, c.ID, body); err != nil {
		return nil, err
	}
	// 客户向已接管会话发言时只确认转达，首事件沿用本次客户消息的标识。
	if c.Human && !q.user.Internal() {
		return eventStream{
			meta:   object{"conversation_id": c.ID, "message_id": id, "intent": "human", "trace_id": nil},
			answer: "您的消息已转达人工技术支持，我们会尽快回复，可在「我的会话」查看进展。", chunk: 12, done: object{"human_mode": true},
		}, nil
	}
	if q.runner == nil {
		return nil, unavailable
	}
	// 客户消息已写入数据库，断线后仍给本轮生成和保存答复留出独立的超时时间。
	turn, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	result, err := q.runner.Run(turn, model.Request{Query: body, TenantID: c.TenantID, UserID: q.user.ID, ConversationID: c.ID, IsInternal: q.user.Internal()})
	if err != nil {
		return nil, err
	}
	// 没有引用时返回空数组，避免客户端收到 null。
	if result.Citations == nil {
		result.Citations = []model.Citation{}
	}
	id = genID("msg")
	meta := object{"intent": nullString(result.Intent), "citations": result.Citations, "card": result.Card,
		"trace_id": nullString(result.TraceID), "ticket_id": nullString(result.TicketID), "need_human": result.NeedHuman, "from_cache": result.FromCache}
	if err := q.db.AssistantMessage(turn, id, c, result.Answer, meta); err != nil {
		return nil, err
	}
	return eventStream{
		meta:   object{"conversation_id": c.ID, "message_id": id, "intent": meta["intent"], "trace_id": meta["trace_id"]},
		answer: result.Answer, chunk: 18,
		done: object{"answer": result.Answer, "card": result.Card, "citations": result.Citations, "ticket_id": meta["ticket_id"], "need_human": result.NeedHuman,
			"need_clarify": result.NeedClarify, "from_cache": result.FromCache, "trace_id": meta["trace_id"]},
	}, nil
}

// eventStream 将已生成的完整答复组织为 SSE 首事件、正文片段和结束事件。
type eventStream struct {
	meta, done object // 分别携带消息标识和最终结果
	answer     string // 按字符分段发送的完整答复
	chunk      int    // 每个正文事件最多包含的 Unicode 码点数
}

// send 依次推送 meta、token 和 done 事件，连接取消或写入失败时停止发送。
func (s eventStream) send(ctx context.Context, w http.ResponseWriter) {
	// 发送响应头前先编码首尾事件，失败时仍能返回普通 HTTP 错误。
	meta, err := json.Marshal(s.meta)
	if err != nil {
		respondError(w, err)
		return
	}
	done, err := json.Marshal(s.done)
	if err != nil {
		respondError(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	send := func(event, data string) bool {
		if ctx.Err() != nil {
			return false
		}
		// 统一换行符并给每行补上 data 前缀，防止正文换行截断 SSE 事件。
		data = strings.ReplaceAll(strings.ReplaceAll(data, "\r\n", "\n"), "\r", "\n")
		_, err := fmt.Fprintf(w, "event: %s\r\ndata: %s\r\n\r\n", event, strings.ReplaceAll(data, "\n", "\r\ndata: "))
		return err == nil && rc.Flush() == nil
	}
	if !send("meta", string(meta)) {
		return
	}
	// 按码点切分，避免把汉字或表情的 UTF-8 字节拆到两个事件中。
	chars := []rune(s.answer)
	for i := 0; i < len(chars); i += s.chunk {
		if !send("token", string(chars[i:min(i+s.chunk, len(chars))])) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
	send("done", string(done))
}
