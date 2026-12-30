package agent

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"unicode"
	"unicode/utf8"

	"dev-support-agent/internal/model"
	"dev-support-agent/internal/skill"
)

// routes 列出各意图涉及的助手，具体并行方式和文档检索时机由编排器决定。
var routes = map[string][]string{
	"doc_qa":       {"doc_rag"},
	"api_error":    {"api_diagnostic", "doc_rag"},
	"rate_limit":   {"api_diagnostic", "billing", "doc_rag"},
	"billing":      {"billing", "doc_rag"},
	"data_quality": {"api_diagnostic", "doc_rag"},
	"ticket":       {"ticket"},
	"chitchat":     {},
}

// entityPatterns 从原问题中提取请求标识、错误码、接口路径和状态码的候选值。
var entityPatterns = map[string]*regexp.Regexp{
	"request_id":  regexp.MustCompile(`req_[0-9A-Za-z_]+`),
	"error_code":  regexp.MustCompile(`[A-Z][A-Z0-9]*_[A-Z0-9_]+`),
	"endpoint":    regexp.MustCompile(`/v\d+/[A-Za-z0-9/_-]+`),
	"http_status": regexp.MustCompile(`[1-5]\d{2}`),
}

// word 将汉字等字母、数字和下划线视为单词字符，弥补正则边界仅识别 ASCII 的限制。
func word(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' }

// supplement 按字段取第一个边界有效的候选值，只补充模型遗漏的实体。
func supplement(query string, entities skill.Entities) {
	for name, pattern := range entityPatterns {
		if entities[name] != "" {
			continue
		}
		for _, p := range pattern.FindAllStringIndex(query, -1) {
			before, _ := utf8.DecodeLastRuneInString(query[:p[0]])
			after, _ := utf8.DecodeRuneInString(query[p[1]:])
			// 接口路径可直接嵌在中文句子中，其他字段须与相邻单词分隔。
			if name == "endpoint" || (!word(before) && !word(after)) {
				entities[name] = query[p[0]:p[1]]
				break
			}
		}
	}
}

// Classify 结合近期对话识别意图，返回路由决策和本次模型调用的词元用量。
func Classify(ctx context.Context, chat model.ChatFunc, query string, history []model.Message) (skill.Decision, int, error) {
	msgs := []model.Message{{Role: "system", Content: intentPrompt}}
	if len(history) > 0 {
		msgs = append(msgs, model.Message{Role: "user", Content: "对话历史：\n" + skill.Recent(history)})
	}
	msgs = append(msgs, model.Message{Role: "user", Content: "用户问题：" + query})
	raw, tokens, err := chat(ctx, "intent", msgs, 0)
	if err != nil {
		return skill.Decision{}, 0, err
	}
	obj := parseJSON(raw)
	intent, _ := obj["intent"].(string)
	// 模型返回未知意图或无法解析的内容时，默认走文档问答。
	if _, ok := routes[intent]; !ok {
		intent = "doc_qa"
	}
	fields, _ := obj["entities"].(map[string]any)
	entities := skill.NonEmpty(fields)
	supplement(query, entities)
	conf, err := strconv.ParseFloat(fmt.Sprint(obj["confidence"]), 64)
	// 无效或非有限的置信度统一按 0.5 处理，是否追问由会话规则决定。
	if err != nil || math.IsNaN(conf) || math.IsInf(conf, 0) {
		conf = .5
	}
	return skill.Decision{Intent: intent, Confidence: conf, Entities: entities, Route: routes[intent]}, tokens, nil
}

// intentPrompt 限定意图和实体的取值，并说明限流、操作指导和具体故障之间的判别顺序。
const intentPrompt = `你是 API 平台技术支持的意图识别器。判断用户问题的意图类型并抽取关键实体。
意图类型（只能选其一）：['doc_qa', 'api_error', 'rate_limit', 'billing', 'data_quality', 'ticket', 'chitchat']
- doc_qa: 询问文档/概念/用法/如何做/如何排查/错误码含义。包括「Webhook 回调如何排查」「签名怎么生成」等操作指导。
- api_error: 针对某次具体调用的报错要做诊断定位（401/403/500/签名/参数等），通常带 request_id 或明确错误码/状态码。
- rate_limit: 只要涉及 429 / QPS 超限 / 限流 / 大量请求被拒，一律归此类（即使提到了接口名）。
- billing: 套餐/调用量/余额/账单/发票/费用/QPS上限与配额规则。
- data_quality: 返回为空/数据不一致/字段缺失等数据质量问题。
- ticket: 明确要求人工、投诉、查询工单。
- chitchat: 与业务无关的闲聊。
消歧规则：提到 429/限流→rate_limit；问「怎么排查/如何配置/是什么含义」的指导类→doc_qa；只有要定位某次具体失败(带request_id或明确错误码)才用 api_error；退款/改价/套餐升降级/变更等商业诉求→billing（由账单模块说明并转人工），不要归 ticket；ticket 仅用于明确要求人工、投诉或查询既有工单。
示例：
  「下午很多429是不是挂了」→ rate_limit
  「Webhook 回调收不到怎么排查」→ doc_qa
  「SIGN_INVALID 是什么原因」→ doc_qa
  「接口返回401，request_id是req_x」→ api_error
实体字段（无则留空字符串）：request_id, error_code, http_status, endpoint, app_id, month(YYYY-MM), webhook_event_id, invoice_id, ticket_id
实体规则：http_status 只放数字状态码(如 401/429/500)；error_code 只放大写字母下划线错误码(如 AUTH_KEY_EXPIRED/SIGN_INVALID)，不要把数字状态码填进 error_code；endpoint 形如 /v1/idcard/verify。
只输出 JSON：{"intent":..., "confidence":0~1, "entities":{...}}`
