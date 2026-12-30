package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"dev-support-agent/internal/mcp"
	"dev-support-agent/internal/model"
	"dev-support-agent/internal/skill"
)

// Tools 约定助手在当前租户和调用链范围内执行工具的入口。
type Tools interface {
	// Execute 在指定范围内调用具名工具，返回结构化数据。
	Execute(context.Context, mcp.Scope, string, mcp.Data) (mcp.Data, error)
}

// Specialists 汇集文档、诊断、账单和工单助手共用的依赖。
type Specialists struct {
	Chat   model.ChatFunc   // 按任务调用对话模型
	Search model.SearchFunc // 按问题和可选错误码检索文档
	Tools  Tools            // 查询业务数据或创建工单
	DB     *sql.DB          // 精确查询错误码手册
}

// rewritePrompt 要求模型把依赖上文的追问改写成独立的检索问题。
const rewritePrompt = "你是检索查询改写器。根据对话历史，把用户最新问题改写为一句不依赖上下文的完整检索查询，只输出改写后的查询本身。"

// Document 检索文档并基于命中内容生成回答，返回检索结果中的引用。
func (a Specialists) Document(ctx context.Context, query, code string, history []model.Message) (Output, error) {
	searchQuery := query
	// 改写仅影响检索，最终生成仍使用原问题。改写为空时沿用原文。
	if len(history) > 0 {
		text, _, err := ask(ctx, a.Chat, "intent", rewritePrompt, fmt.Sprintf("对话历史：\n%s\n\n最新问题：%s\n\n改写后的查询：", skill.Recent(history), query), 0)
		if err != nil {
			return Output{}, err
		}
		if text = strings.TrimSpace(text); text != "" {
			searchQuery = text
		}
	}
	result, err := a.Search(ctx, searchQuery, code)
	if err != nil {
		return Output{}, err
	}
	// 未命中时直接返回固定文本，跳过生成，也不产生回答卡片。
	if !result.Hit {
		return Output{Answer: noHit}, nil
	}
	user := fmt.Sprintf("【参考资料】\n%s\n\n【用户问题】\n%s", result.Context, query)
	out, err := generate(ctx, a.Chat, "rag_generate", ragPrompt, user, 300)
	out.Citations = result.Citations
	return out, err
}

// explain 将工具证据和文档回答一并交给模型解释，并累计文档生成与解释的词元用量。
func (a Specialists) explain(ctx context.Context, task, system, query string, evidence mcp.Data, doc Output) (Output, error) {
	raw, err := json.Marshal(evidence)
	if err != nil {
		return Output{}, err
	}
	user := fmt.Sprintf("【用户问题】%s\n\n【证据】%s\n\n【文档】%s", query, raw, doc.Answer)
	out, err := generate(ctx, a.Chat, task, system, user, 200)
	if err != nil {
		return Output{}, err
	}
	out.Evidence = evidence
	out.Citations = doc.Citations
	out.Tokens += doc.Tokens
	return out, nil
}

// noHit 在检索依据不足时提示用户可联系人工支持。
const noHit = `抱歉，我在现有文档中没有找到能确定回答这个问题的依据。为避免给你错误信息，建议转人工技术支持进一步确认，我可以帮你创建工单。`

// ragPrompt 约束文档回答的依据、适用范围和卡片格式。
const ragPrompt = `你是 API 平台的技术支持助手。只能基于【参考资料】回答，不得编造文档之外的接口能力。若资料不足以回答，conclusion 中明确说明不确定。涉及费用/合同以后台数据和正式合同为准。
输出 JSON：{"conclusion":"直接回答/结论", "steps":["关键说明或可执行步骤"]}。只输出 JSON。`
