package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"dev-support-agent/internal/config"
	"dev-support-agent/internal/model"
	_ "github.com/go-sql-driver/mysql"
)

// TestHTTPMySQL 使用已导入测试数据并开启 parseTime 的隔离 MySQL 库，验证从登录、会话到工单和调用链的完整流程。
func TestHTTPMySQL(t *testing.T) {
	dsn := os.Getenv("DEVSUPPORT_HTTP_TEST_DSN")
	if dsn == "" {
		t.Skip("set DEVSUPPORT_HTTP_TEST_DSN to an isolated seeded test database")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cfg := &config.Config{JWTAlgorithm: "HS256", JWTExpireMinutes: 60, JWTSecret: "fixture", KnowledgeDir: "../../data/knowledge"}
	// 问答、回复建议和评测均使用固定结果，避免依赖外部模型服务。
	runner := runFunc(func(_ context.Context, q model.Request) (model.Result, error) {
		return model.Result{Intent: "doc_qa", Answer: "答复", TraceID: "trace_test"}, nil
	})
	suggest := func(_ context.Context, task string, messages []model.Message, temp float64) (string, int, error) {
		if task != "summarize" || temp != 0.3 || !strings.Contains(messages[1].Content, "客户: 测试") {
			t.Fatal(task, temp, messages)
		}
		return "secret", 0, nil
	}
	h := NewServer(db, cfg, runner, suggest, func(context.Context) (object, error) { return object{"total": 15}, nil }, func(s string) string { return strings.ReplaceAll(s, "secret", "***") })
	call := func(method, path, body, token string, code int) object {
		t.Helper()
		w := perform(h, method, path, body, token)
		var v object
		if w.Code != code || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatalf("%s %s got %d %s", method, path, w.Code, w.Body)
		}
		return v
	}
	login := func(name string) string {
		return call("POST", "/api/auth/login", fmt.Sprintf(`{"username":%q,"password":"password123"}`, name), "", 200)["access_token"].(string)
	}
	// 由 python-jose 签发的旧令牌仍声称用户是管理员，实际权限应以数据库的当前角色为准。
	const pythonToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1X2FjbWVfZGV2IiwidGVuYW50X2lkIjoidF9wbGF0Zm9ybSIsInJvbGUiOiJhZG1pbiIsImV4cCI6NDEwMjQ0NDgwMH0.N095TIbRjY9fC6W-Gz-JeH8ZoRGNXTd3mxWAehpDF2I"
	if u := call("GET", "/api/auth/me", "", pythonToken, 200); u["role"] != "customer_dev" || u["tenant_id"] != "t_acme" {
		t.Fatal(u)
	}
	call("GET", "/api/metrics", "", pythonToken, 403)
	customer, support, other := login("dev_acme"), login("support1"), login("dev_globex")
	call("POST", "/api/auth/login", `{"username":"dev_acme","password":"bad"}`, "", 401)
	call("GET", "/api/auth/me", "", customer, 200)
	call("GET", "/api/docs", "", customer, 200)
	call("GET", "/api/docs/01", "", customer, 200)
	call("GET", "/api/docs/00", "", customer, 404)
	w := perform(h, "POST", "/api/chat", `{"message":"测试"}`, customer)
	var meta object
	if w.Code != 200 || json.Unmarshal([]byte(strings.TrimPrefix(strings.Split(w.Body.String(), "\r\n\r\n")[0], "event: meta\r\ndata: ")), &meta) != nil {
		t.Fatal(w)
	}
	// 从首个 SSE 事件取出会话标识，清理时只删除本次测试关联的数据。
	id := meta["conversation_id"].(string)
	t.Cleanup(func() {
		for _, query := range []string{
			"DELETE FROM audit_log WHERE detail=CONCAT('conversation=',?)",
			"DELETE FROM audit_log WHERE SUBSTRING_INDEX(detail,' ',1)=CONCAT('ticket=',(SELECT ticket_id FROM ticket WHERE conversation_id=? LIMIT 1))",
			"DELETE FROM feedback WHERE conversation_id=?",
			"DELETE FROM ticket WHERE conversation_id=?",
			"DELETE FROM message WHERE conversation_id=?",
			"DELETE FROM conversation WHERE id=?",
		} {
			if _, err := db.Exec(query, id); err != nil {
				t.Error(err)
			}
		}
	})
	conv := "/api/conversations/" + id
	work := "/api/workbench/conversations/" + id
	call("GET", "/api/conversations", "", customer, 200)
	call("GET", conv, "", other, 403)
	disconnectDuringGeneration(t, h.(*server), customer, id)
	refreshed := call("GET", conv, "", customer, 200)["messages"].([]any)
	if len(refreshed) != 4 || refreshed[2].(object)["content"] != "断线测试" || refreshed[3].(object)["content"] != "断线后完成" || refreshed[3].(object)["meta"].(object)["trace_id"] != "tr_disconnect" {
		t.Fatalf("incomplete turn after refresh: %v", refreshed)
	}
	call("POST", conv+"/messages", `{"content":"secret"}`, customer, 200)
	call("POST", work+"/takeover", "", customer, 403)
	call("POST", work+"/takeover", "", support, 200)
	if call("GET", work+"/suggest_reply", "", support, 200)["suggestion"] != "***" {
		t.Fatal("unmasked suggestion")
	}
	call("POST", work+"/reply", `{"content":"secret"}`, support, 200)
	w = perform(h, "POST", "/api/chat", fmt.Sprintf(`{"message":"人工","conversation_id":%q}`, id), customer)
	if !strings.Contains(w.Body.String(), `"human_mode":true`) {
		t.Fatal(w)
	}
	msgs := call("GET", conv, "", customer, 200)["messages"].([]any)
	if len(msgs) != 7 || msgs[4].(object)["content"] != "***" || msgs[5].(object)["meta"].(object)["by"] != "human" || msgs[6].(object)["content"] != "人工" {
		t.Fatal(msgs)
	}
	for _, kind := range []string{"resolved", "unresolved"} {
		call("POST", "/api/feedback", fmt.Sprintf(`{"conversation_id":%q,"type":%q}`, id, kind), customer, 200)
	}
	tk := call("POST", "/api/feedback", fmt.Sprintf(`{"conversation_id":%q,"type":"need_human"}`, id), customer, 200)["ticket_id"].(string)
	if !strings.HasPrefix(tk, "tk_20260615_") {
		t.Fatal(tk)
	}
	call("GET", "/api/tickets", "", customer, 200)
	call("GET", "/api/tickets/"+tk, "", other, 403)
	if call("GET", "/api/tickets/"+tk, "", customer, 200)["title"] != "人工" {
		t.Fatal("wrong title")
	}
	wt := "/api/workbench/tickets/" + tk
	call("GET", "/api/workbench/tickets?tenant_id=t_acme&priority=P2&status=new", "", support, 200)
	call("GET", wt, "", support, 200)
	call("POST", wt, `{"status":"nope"}`, support, 400)
	call("POST", wt, `{"status":"processing","assignee":"support1","note":"note"}`, support, 200)
	var audits int
	if err := db.QueryRow("SELECT count(*) FROM audit_log WHERE detail=? OR detail=?", "conversation="+id, "ticket="+tk+" status=processing assignee=support1 note=note").Scan(&audits); err != nil || audits != 3 {
		t.Fatal(audits, err)
	}
	call("GET", "/api/traces?limit=bad", "", support, 422)
	traceID := "tr_" + id
	t.Cleanup(func() {
		for _, stmt := range []string{"DELETE FROM tool_call_log WHERE trace_id=?", "DELETE FROM agent_trace WHERE trace_id=?"} {
			if _, err := db.Exec(stmt, traceID); err != nil {
				t.Error(err)
			}
		}
		if _, err := db.Exec("DELETE FROM token_usage WHERE conversation_id=?", id); err != nil {
			t.Error(err)
		}
	})
	// 故意倒序插入步骤，确认详情按执行顺序返回。
	for _, step := range []int{2, 1} {
		if _, err := db.Exec(`INSERT INTO agent_trace
 (trace_id,conversation_id,tenant_id,agent_name,step_order,input_summary,output_summary,status,duration_ms,token_usage,hit_docs,created_at)
 VALUES (?,?,'t_acme','support',?,'','','ok',?,?,'[]',UTC_TIMESTAMP())`, traceID, id, step, 10*step, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO tool_call_log
 (trace_id,tenant_id,tool_name,args_summary,result_summary,status,duration_ms,created_at)
 VALUES (?,'t_acme','find','req_http_fixture','','ok',1,UTC_TIMESTAMP())`, traceID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO token_usage
 (tenant_id,conversation_id,model,prompt_tokens,completion_tokens,total_tokens,created_at)
 VALUES ('t_acme',?,'mixed',0,0,3,UTC_TIMESTAMP())`, id); err != nil {
		t.Fatal(err)
	}
	traces := call("GET", "/api/traces?request_id=req_http_fixture&ticket_id="+tk+"&tenant_id=t_acme&conversation_id="+id, "", support, 200)["traces"].([]any)
	if len(traces) != 1 || traces[0].(object)["trace_id"] != traceID {
		t.Fatal(traces)
	}
	detail := call("GET", "/api/traces/"+traceID, "", support, 200)
	if detail["total_duration_ms"] != float64(30) || detail["total_tokens"] != float64(3) || detail["steps"].([]any)[0].(object)["step_order"] != float64(1) || len(detail["tool_calls"].([]any)) != 1 {
		t.Fatal(detail)
	}

	call("GET", "/api/traces/unknown", "", support, 404)
	stats := call("GET", "/api/metrics", "", support, 200)
	if len(stats["token_cost_by_tenant"].([]any)) == 0 {
		t.Fatal(stats)
	}
	call("POST", "/api/eval/run", "", support, 200)
}
