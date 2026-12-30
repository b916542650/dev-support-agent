package agent

import (
	"context"
	"strings"

	"dev-support-agent/internal/mcp"
)

// Billing 根据租户的套餐、用量、账单和计费文档解释费用，并标记需要人工处理的商业诉求。
func (a Specialists) Billing(ctx context.Context, scope mcp.Scope, query string, entities map[string]string) (Output, error) {
	highRisk := false
	for _, term := range riskTerms {
		if strings.Contains(query, term) {
			highRisk = true
			break
		}
	}
	evidence := mcp.Data{}
	if plan, err := a.Tools.Execute(ctx, scope, "query_plan", mcp.Data{}); err == nil && plan["found"] == true {
		evidence["plan"] = plan
	}
	args := mcp.Data{}
	// 用量和账单共用月份条件，未指定时沿用各工具的默认查询范围。
	if month := entities["month"]; month != "" {
		args["month"] = month
	}
	if usage, err := a.Tools.Execute(ctx, scope, "query_usage", args); err == nil && usage["found"] == true {
		evidence["usage"] = usage["usage"]
	}
	if bill, err := a.Tools.Execute(ctx, scope, "query_bill", args); err == nil && bill["found"] == true {
		evidence["bills"] = bill["bills"]
	}
	doc, err := a.Document(ctx, "套餐计费规则、账单费用构成与超额计费", "", nil)
	if err != nil {
		return Output{}, err
	}
	// 此处只提示模型说明处理边界，实际转人工由编排器根据标记处理。
	if highRisk {
		query += "\n注意：用户请求涉及高风险商业操作，结论中需明确告知不能直接执行、将转人工/商务跟进。"
	}
	out, err := a.explain(ctx, "billing_explain", billingPrompt, query, evidence, doc)
	out.NeedHuman = highRisk
	return out, err
}

// riskTerms 列出需人工确认的商业操作关键词，按原问题中的子串匹配。
var riskTerms = []string{"退款", "退费", "改价", "调价", "重置", "降套餐", "降级", "降到", "升到", "改成", "套餐变更", "变更套餐", "改套餐", "换套餐", "退订", "解约", "取消套餐"}

// billingPrompt 要求模型引用实际费用和用量，并说明商业操作的处理权限。
const billingPrompt = `你是 API 平台账单助手。基于【证据】(真实套餐/用量/账单数据)与【文档】解释账单/套餐问题。必须直接使用证据中的真实数字（套餐配额、各月调用量、基础/超额费用），不要说无法查看数据。账单上涨要对比月度用量并说明费用构成(基础费用 vs 超额费用)。退款、改价、套餐升降级等商业操作不能直接执行，需说明将转人工/商务。
输出 JSON：{"conclusion":"一句话结论", "evidence":["引用到的真实数据点"], "steps":["建议操作"]}。只输出 JSON。`
