package agent

// RuleReply 按意图选择无需调用模型的降级文案，未匹配时返回通用提示。
func RuleReply(intent string) string {
	if reply, ok := ruleReplies[intent]; ok {
		return reply
	}
	return defaultReply
}

// ruleReplies 为各类问题预设服务不可用时的回复，工单操作由调用方执行。
var ruleReplies = map[string]string{
	"api_error":    "抱歉，诊断服务暂时不可用。我已为你登记问题并转交人工技术支持，请稍候。",
	"rate_limit":   "抱歉，诊断服务暂时不可用。常见的 429 处理是本地限速 + 指数退避重试，必要时升级套餐。我已转交人工进一步核查。",
	"billing":      "抱歉，账单服务暂时不可用。我已登记你的账单问题并转交人工处理。",
	"data_quality": "抱歉，处理服务暂时不可用。我已登记你的数据质量问题并转交人工核查。",
	"doc_qa":       "抱歉，问答服务暂时不可用，请稍后重试，或转人工技术支持。",
	"ticket":       "已收到你的请求，正在为你转接人工技术支持。",
	"chitchat":     "抱歉，我现在有点忙，请稍后再试。",
}

// defaultReply 在意图缺失或未知时提示用户将由人工跟进。
const defaultReply = `抱歉，服务暂时不可用。我已登记你的问题并转交人工技术支持，请稍候。`
