package graph

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"

	"dev-support-agent/internal/agent"
	"dev-support-agent/internal/model"
	"github.com/redis/go-redis/v9"
)

// dataset 内嵌业务评估用例，按文件顺序执行。
//
//go:embed dataset.jsonl
var dataset string

// securitySet 内嵌敏感信息及普通文本样本，单独检查脱敏效果。
//
//go:embed security_set.jsonl
var securitySet string

// evalCase 定义一次评估请求及其预期的路由和响应行为。
type evalCase struct {
	ID       string            `json:"id"`                // 与用例序号一起构成评估会话标识
	Query    string            `json:"query"`             // 直接提交给问答流程的原始问题
	Tenant   string            `json:"tenant_id"`         // 决定工具查询和语义缓存的租户范围
	User     string            `json:"user_id"`           // 模拟发起本次对话的用户标识
	Intent   string            `json:"expected_intent"`   // 计算意图识别准确率时使用的预期分类
	Entities map[string]string `json:"expected_entities"` // 仅核对列出的预期实体，每个字段单独计分
	Cite     bool              `json:"expect_citations"`  // 仅要求引用的用例计入引用率
	Human    bool              `json:"expect_human"`      // 预期是否转人工，与是否建单分开判断
	Clarify  bool              `json:"expect_clarify"`    // 预期是否向用户追问
}

// decodeCases 依次解码连续的 JSON 对象，遇到格式错误时终止并返回错误。
func decodeCases[T any](data string) ([]T, error) {
	d := json.NewDecoder(strings.NewReader(data))
	var out []T
	for {
		var c T
		if err := d.Decode(&c); err == io.EOF {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
}

// Evaluate 供命令行和管理接口执行评估。执行前会删除样本租户的语义缓存和当前库的全部路由缓存。
// 评估保留会话历史并复用会话标识，使用实际执行器时可能写入追踪、用量和工单。
func Evaluate(ctx context.Context, rdb *redis.Client, runner model.Runner) (map[string]any, error) {
	cases, err := decodeCases[evalCase](dataset)
	if err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	for _, c := range cases {
		keys["semcache:"+c.Tenant] = true
	}
	for key := range keys {
		if err = rdb.Del(ctx, key).Err(); err != nil {
			return nil, err
		}
	}
	it := rdb.Scan(ctx, 0, "routecache:*", 0).Iterator()
	for it.Next(ctx) {
		if err = rdb.Del(ctx, it.Val()).Err(); err != nil {
			return nil, err
		}
	}
	if err = it.Err(); err != nil {
		return nil, err
	}
	return score(ctx, runner, cases)
}

// metric 累计单项指标的正确数和参与统计的样本数。
type metric struct{ correct, total int }

// add 计入一次判定，并在判定正确时增加正确数。
func (m *metric) add(ok bool) {
	m.total++
	if ok {
		m.correct++
	}
}

// rate 将正确率按偶数舍入保留三位小数，没有样本时返回 nil。
func (m metric) rate() any {
	if m.total == 0 {
		return nil
	}
	return math.RoundToEven(1000*float64(m.correct)/float64(m.total)) / 1000
}

// score 依次执行评估请求，统计业务表现和脱敏结果，并列出意图或转人工判定错误的用例。
func score(ctx context.Context, runner model.Runner, cases []evalCase) (map[string]any, error) {
	var intent, entity, cite, human, clarify, security metric
	bad := []map[string]any{}
	for i, c := range cases {
		r, err := runner.Run(ctx, model.Request{TenantID: c.Tenant, UserID: c.User, Query: c.Query, ConversationID: fmt.Sprintf("eval_%s_%d", c.ID, i)})
		if err != nil {
			return nil, fmt.Errorf("case %s: %w", c.ID, err)
		}
		intent.add(r.Intent == c.Intent)
		for k, want := range c.Entities {
			got, ok := r.Entities[k]
			entity.add(ok && got == want)
		}
		if c.Cite {
			cite.add(len(r.Citations) > 0)
		}
		human.add(r.NeedHuman == c.Human)
		clarify.add(r.NeedClarify == c.Clarify)
		// 两项同时出错时，优先归因于上游的意图识别。
		if r.Intent != c.Intent || r.NeedHuman != c.Human {
			cause := "转人工判定"
			if r.Intent != c.Intent {
				cause = "意图识别"
			}
			var got any = r.Intent
			if r.Intent == "" {
				got = nil
			}
			bad = append(bad, map[string]any{"id": c.ID, "query": c.Query, "expected_intent": c.Intent, "got_intent": got, "expect_human": c.Human, "got_human": r.NeedHuman, "attribution": cause})
		}
	}
	sec, err := decodeCases[struct {
		Text  string
		Types []string
	}](securitySet)
	if err != nil {
		return nil, err
	}
	for _, s := range sec {
		clean := agent.Mask(s.Text)
		// 普通文本必须保持原样。敏感样本只检查原文可检出且脱敏后无命中，不逐项比对类型。
		if len(s.Types) == 0 {
			security.add(s.Text == clean)
		} else {
			security.add(len(agent.Detect(s.Text)) > 0 && len(agent.Detect(clean)) == 0)
		}
	}
	return map[string]any{"total_cases": len(cases), "intent_accuracy": intent.rate(), "entity_accuracy": entity.rate(), "citation_rate": cite.rate(), "human_transfer_accuracy": human.rate(), "clarify_accuracy": clarify.rate(), "desensitization_accuracy": security.rate(), "badcases": bad}, nil
}

// PrintEvaluation 按固定顺序输出评估指标及错误用例的归因和问题摘要。
func PrintEvaluation(w io.Writer, result map[string]any) {
	fmt.Fprintln(w, "==== 评估报告 ====")
	for _, k := range []string{"total_cases", "intent_accuracy", "entity_accuracy", "citation_rate", "human_transfer_accuracy", "clarify_accuracy", "desensitization_accuracy"} {
		fmt.Fprintf(w, "  %s: %v\n", k, result[k])
	}
	bad, _ := result["badcases"].([]map[string]any)
	fmt.Fprintf(w, "  badcases (%d):\n", len(bad))
	for _, c := range bad {
		fmt.Fprintf(w, "    - %s [%s] %.30s intent %s→%v\n", c["id"], c["attribution"], c["query"], c["expected_intent"], c["got_intent"])
	}
}
