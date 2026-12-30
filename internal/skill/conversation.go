// Package skill 为意图识别和专用助手提供近期消息拼接、实体转换与追问规则。
package skill

import (
	"strings"

	"dev-support-agent/internal/model"
)

// Recent 按原顺序拼接最近四条消息，每行保留角色和内容，供意图识别和检索改写共用。
func Recent(history []model.Message) string {
	lines := make([]string, 0, 4)
	for _, msg := range history[max(0, len(history)-4):] {
		lines = append(lines, msg.Role+": "+msg.Content)
	}
	return strings.Join(lines, "\n")
}

// Clarify 返回需要向用户追问的内容，空字符串表示可以继续处理。
func Clarify(intent string, confidence, threshold float64, entities map[string]string) string {
	// 接口报错优先补齐请求标识或错误码，单有接口路径和状态码仍需追问。
	if intent == "api_error" && entities["request_id"] == "" && entities["error_code"] == "" {
		return "为帮你准确定位，请提供以下任一信息：request_id、出错的接口名，或返回的错误码/HTTP状态码（最多 3 项即可）。"
	}
	// 闲聊无需确认业务类型，其他意图仅在置信度低于阈值时追问。
	if confidence < threshold && intent != "chitchat" {
		return "我不太确定你的问题类型，能补充一下具体场景吗？比如是接口报错、账单费用，还是文档用法？"
	}
	return ""
}
