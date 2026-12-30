package agent

import (
	"context"
	"strings"
	"testing"

	"dev-support-agent/internal/model"
)

// TestClassifyAndExtract 验证历史消息传递、代码块内的结果解析，以及模型实体优先于正则候选值。
func TestClassifyAndExtract(t *testing.T) {
	chat := func(_ context.Context, task string, m []model.Message, temp float64) (string, int, error) {
		if task != "intent" || temp != 0 || len(m) != 3 || !strings.Contains(m[1].Content, "user: hi") {
			t.Errorf("bad task %q: %v", task, m)
		}
		return "结果：\n```json\n" + `{"intent":"rate_limit","confidence":"0.8","entities":{"http_status":429,"endpoint":"/v2/name","empty":""}}` + "\n```", 7, nil
	}
	r, tok, err := Classify(t.Context(), chat, "req_1 SIGN_INVALID /v1/name 401", []model.Message{{Role: "user", Content: "hi"}})
	if err != nil || tok != 7 || r.Confidence != .8 || r.Intent != "rate_limit" || len(r.Route) != 3 || r.Entities["http_status"] != "429" || r.Entities["endpoint"] != "/v2/name" || r.Entities["request_id"] != "req_1" || r.Entities["error_code"] != "SIGN_INVALID" || len(r.Entities) != 4 {
		t.Fatalf("%+v %v", r, err)
	}
}

// TestBadIntentAndUnicodeBoundaries 验证意图和置信度的默认值，并排除与汉字相连的请求标识和状态码。
func TestBadIntentAndUnicodeBoundaries(t *testing.T) {
	for _, response := range []string{"invalid", `{"intent":"other","confidence":"?"}`} {
		r, _, err := Classify(t.Context(), func(context.Context, string, []model.Message, float64) (string, int, error) { return response, 1, nil }, "是req_x和401，req_y 500", nil)
		if err != nil || r.Intent != "doc_qa" || r.Confidence != .5 || r.Entities["request_id"] != "req_y" || r.Entities["http_status"] != "500" {
			t.Fatal(r, err)
		}
	}
}

// TestNormalizeAndRender 验证单条证据、空步骤和首尾空白经整理后的卡片排版。
func TestNormalizeAndRender(t *testing.T) {
	c := normalizeCard(parseJSON(`{"conclusion":" 可以 ","evidence":" 401 ","steps":[" 补签 ","","重试"]}`))
	if got := c.Render(); got != "**结论**：可以\n\n**证据**：\n- 401\n\n**建议步骤**：\n1. 补签\n2. 重试" {
		t.Error(got)
	}
}
