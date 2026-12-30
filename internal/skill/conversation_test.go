package skill

import (
	"strings"
	"testing"

	"dev-support-agent/internal/model"
)

// TestHistoryAndClarification 验证最近四条消息的顺序、报错定位条件、置信度边界和闲聊例外。
func TestHistoryAndClarification(t *testing.T) {
	history := []model.Message{{Role: "user", Content: "discard"}, {Role: "assistant", Content: "a"}, {Role: "user", Content: "b"}, {Role: "assistant", Content: "c"}, {Role: "user", Content: "d"}}
	if got := Recent(history); got != "assistant: a\nuser: b\nassistant: c\nuser: d" {
		t.Fatal(got)
	}
	entities := map[string]string{"http_status": "401", "endpoint": "/v1"}
	if q := Clarify("api_error", 1, .6, entities); !strings.Contains(q, "request_id") {
		t.Fatalf("status alone was accepted: %q", q)
	}
	entities["request_id"] = "req_q"
	for _, x := range []struct {
		intent string
		conf   float64
		ask    bool
	}{{"api_error", .6, false}, {"billing", .59, true}, {"chitchat", .1, false}, {"data_quality", .8, false}} {
		if (Clarify(x.intent, x.conf, .6, entities) != "") != x.ask {
			t.Error(x)
		}
	}
}
