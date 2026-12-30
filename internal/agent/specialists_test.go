package agent

import (
	"context"
	"strings"
	"testing"

	"dev-support-agent/internal/mcp"
	"dev-support-agent/internal/model"
)

// testTools 用函数模拟工具调用，便于构造查询结果并检查建单参数。
type testTools func(string, mcp.Data) (mcp.Data, error)

// Execute 将工具名称和参数转交给测试提供的函数。
func (f testTools) Execute(_ context.Context, _ mcp.Scope, name string, args mcp.Data) (mcp.Data, error) {
	return f(name, args)
}

// TestRewriteOnlyForSearch 验证改写仅用于检索，回答使用原问题，词元统计仅包含回答生成。
func TestRewriteOnlyForSearch(t *testing.T) {
	a := Specialists{
		Chat: func(_ context.Context, task string, m []model.Message, temp float64) (string, int, error) {
			if task == "intent" && temp == 0 && strings.Contains(m[1].Content, "user: 上文") {
				return "改写", 7, nil
			}
			if task != "rag_generate" || temp != .2 || !strings.Contains(m[1].Content, "原问题") || !strings.Contains(m[1].Content, "正文") {
				t.Errorf("unexpected task %s, %v", task, m)
			}
			return `{"conclusion":"回答","steps":"做法"}`, 13, nil
		},
		Search: func(_ context.Context, q, code string) (model.SearchResult, error) {
			if q != "改写" || code != "" {
				t.Error(q, code)
			}
			return model.SearchResult{Context: "正文", Hit: true, Citations: []model.Citation{{Index: 1}}}, nil
		},
	}
	o, err := a.Document(t.Context(), "原问题", "", []model.Message{{Role: "user", Content: "上文"}})
	if err != nil || o.Tokens != 13 || len(o.Citations) != 1 || !strings.Contains(o.Answer, "1. 做法") {
		t.Fatal(o, err)
	}
}

// TestNoLogAndHighRisk 验证缺失日志触发建单、工单保留证据并截断标题，以及高风险账单诉求触发转人工。
func TestNoLogAndHighRisk(t *testing.T) {
	var ticket mcp.Data
	a := Specialists{
		Tools: testTools(func(name string, args mcp.Data) (mcp.Data, error) {
			if name == "create_ticket" {
				ticket = args
				return mcp.Data{"ticket_id": "tk_1"}, nil
			}
			return mcp.Data{"found": false}, nil
		}),
		Chat: func(_ context.Context, task string, m []model.Message, temp float64) (string, int, error) {
			if task == "billing_explain" && !strings.Contains(m[1].Content, "账单为什么上涨") && !strings.Contains(m[1].Content, "高风险") {
				t.Error("missing risk note")
			}
			return `{"conclusion":"结论"}`, 5, nil
		},
		Search: func(context.Context, string, string) (model.SearchResult, error) { return model.SearchResult{}, nil },
	}
	s := mcp.Scope{}
	e := map[string]string{"request_id": "req_1"}
	o, err := a.Diagnose(t.Context(), s, "问题", e, false)
	if err != nil || !o.NeedTicket || o.NeedHuman {
		t.Fatal(o, err)
	}
	id, msg := a.Ticket(t.Context(), s, model.Request{Query: strings.Repeat("问", 61)}, "api_error", e, o)
	if id != "tk_1" || !strings.Contains(msg, "P1") || ticket["title"] != strings.Repeat("问", 60) || !strings.Contains(ticket["evidence"].(string), "req_1") {
		t.Fatal(id, msg, ticket)
	}
	for _, tc := range []struct {
		q     string
		human bool
	}{{"退款", true}, {"降级", true}, {"账单为什么上涨", false}} {
		o, err = a.Billing(t.Context(), s, tc.q, nil)
		if err != nil || o.NeedHuman != tc.human || o.NeedTicket {
			t.Error(tc, o, err)
		}
	}
}

// TestDiagnosisEscalation 验证不同类型的诊断标记如何转换为建单建议。
func TestDiagnosisEscalation(t *testing.T) {
	for _, tc := range []struct {
		flag string
		want bool
	}{{"true", true}, {"1", true}, {`"yes"`, true}, {"false", false}, {"0", false}, {"null", false}} {
		out, err := generate(t.Context(), func(context.Context, string, []model.Message, float64) (string, int, error) {
			return `{"conclusion":"未定位","need_ticket":` + tc.flag + `}`, 1, nil
		}, "diagnose", "", "", 200)
		if err != nil || out.NeedTicket != tc.want {
			t.Error(tc, out, err)
		}
	}
}
