package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"dev-support-agent/internal/mcp"
	"dev-support-agent/internal/model"
)

// optional 将空字符串转换为 nil，表示未提供可选的工具参数。
func optional(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Ticket 按意图确定分类和优先级，提交问题、关联请求及诊断证据，返回工单号和提示语。
func (a Specialists) Ticket(ctx context.Context, s mcp.Scope, req model.Request, intent string, e map[string]string, diagnosis Output) (string, string) {
	category, priority := "咨询", "P3"
	switch intent {
	case "api_error", "rate_limit":
		category, priority = "API报错", "P1"
	case "billing":
		category, priority = "套餐账单", "P2"
	case "data_quality":
		category, priority = "数据质量", "P2"
	case "ticket":
		category, priority = "故障投诉", "P2"
	}
	requests := []string{}
	if id := e["request_id"]; id != "" {
		requests = append(requests, id)
	}
	query := strings.TrimSpace(req.Query)
	title := limit(query, 60)
	if title == "" {
		title = category + "工单"
	}
	// 直接转人工时可能没有诊断数据，统一把证据序列化为空对象。
	if diagnosis.Evidence == nil {
		diagnosis.Evidence = mcp.Data{}
	}
	evidence, err := json.Marshal(diagnosis.Evidence)
	if err != nil {
		return "", "工单创建失败：" + err.Error()
	}
	// 一次建单交由工具层管理重试，同次执行的重试沿用同一工单标识。
	data, err := a.Tools.Execute(ctx, s, "create_ticket", mcp.Data{
		"title": title, "category": category, "priority": priority, "summary": limit(query, 500),
		"related_request_ids": requests, "related_endpoint": optional(e["endpoint"]), "error_code": optional(e["error_code"]),
		"evidence": limit(string(evidence), 2000), "ai_diagnosis": limit(diagnosis.Answer, 2000),
		"user_id": req.UserID, "conversation_id": req.ConversationID,
	})
	if err != nil {
		// 工具错误将展示给用户，先遮盖其中的敏感信息。
		return "", "工单创建失败：" + Mask(err.Error())
	}
	id, _ := data["ticket_id"].(string)
	return id, fmt.Sprintf("已为你创建工单 %s（%s，优先级 %s），技术支持会尽快跟进。", id, category, priority)
}
