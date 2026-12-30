package graph

import (
	"context"
	"crypto/md5"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dev-support-agent/internal/config"
	"dev-support-agent/internal/model"
	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// TestCompileGraph 验证节点、连线和分支可以在不连接外部服务时完成编译。
func TestCompileGraph(t *testing.T) {
	if _, err := (&orchestrator{}).compile(); err != nil {
		t.Fatal(err)
	}
}

// TestOrchestratorInTestStores 在独立的 MySQL 和 Redis 中验证各意图的路由、建单、脱敏、缓存和用量记录。
func TestOrchestratorInTestStores(t *testing.T) {
	url, dsn := os.Getenv("DEVSUPPORT_TEST_REDIS_URL"), os.Getenv("DEVSUPPORT_TEST_MYSQL_DSN")
	if url == "" || dsn == "" {
		t.Skip("requires isolated seeded MySQL and Redis")
	}
	opts, e := redis.ParseURL(url)
	if e != nil {
		t.Fatal(e)
	}
	cache := redis.NewClient(opts)
	defer cache.Close()
	db, e := sql.Open("mysql", dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	ctx := t.Context()
	cfg := &config.Config{ToolTimeout: 2 * time.Second, IntentConfidenceThreshold: .6, SemanticCacheSimThreshold: .95}
	prefix := "test_" + uuid.NewString()
	for _, tc := range []struct {
		intent, q, tenant      string
		ticket, human, clarify bool
		tokens                 int
	}{
		{"api_error", "缺少信息", "t_acme", false, false, true, 1},
		{"api_error", "req_20260615_8842", "t_acme", false, false, false, 2},
		{"api_error", "req_missing", "t_acme", true, false, false, 3},
		{"billing", "退款", "t_acme", true, true, false, 3},
		{"rate_limit", "/v1/risk/score", "t_globex", false, false, false, 6},
		{"rate_limit", "半失败 /v1/risk/score", "t_globex", false, false, false, 3},
		{"data_quality", "/v1/company/query", "t_acme", false, false, false, 3},
		{"ticket", "查工单", "t_acme", true, true, false, 1},
		{"doc_qa", "文档", prefix, false, false, false, 2},
		{"doc_qa", "无命中", prefix + "miss", false, false, false, 1},
		{"chitchat", "你好", "t_acme", false, false, false, 2},
		{"", "模型失败", "t_acme", true, true, false, 0},
	} {
		t.Run(tc.q, func(t *testing.T) {
			conv := "test_" + uuid.NewString()
			q := conv + " " + tc.q
			defer cache.Del(ctx, fmt.Sprintf("routecache:%x", md5.Sum([]byte(q))))
			if tc.intent == "doc_qa" {
				defer cache.Del(ctx, "semcache:"+tc.tenant)
			}
			var calls atomic.Int32
			gate := make(chan struct{})
			chat := func(ctx context.Context, task string, m []model.Message, temp float64) (string, int, error) {
				switch task {
				case "intent":
					if tc.intent == "" {
						return "", 0, errors.New("model unavailable")
					}
					return fmt.Sprintf(`{"intent":"%s","confidence":0.95}`, tc.intent), 1, nil
				case "summarize":
					return "整合结论", 1, nil
				case "chitchat":
					return "联系13912345678", 1, nil
				case "diagnose":
					if strings.Contains(tc.q, "半失败") {
						return "", 0, errors.New("diagnostic failure")
					}
					if strings.Contains(tc.q, "8842") && !strings.Contains(m[1].Content, "apikey_status") {
						t.Error("missing API key evidence")
					}
				case "billing_explain":
					if !strings.Contains(m[1].Content, "monthly_quota") {
						t.Error("missing plan")
					}
				}
				return `{"conclusion":"回复13912345678","steps":["13912345678"]}`, 1, nil
			}
			search := func(ctx context.Context, q, code string) (model.SearchResult, error) {
				if tc.intent == "rate_limit" {
					// 两个助手都进入检索后才放行，防止串行执行也通过测试。
					if calls.Add(1) == 2 {
						close(gate)
					}
					select {
					case <-gate:
					case <-time.After(3 * time.Second):
						t.Error("specialists did not overlap")
					}
				}
				return model.SearchResult{Hit: tc.q != "无命中", Citations: []model.Citation{{DocTitle: "说明"}}}, nil
			}
			embed := func(context.Context, []string) ([][]float32, error) { return [][]float32{{1, 0}}, nil }
			runner := New(db, cache, cfg, chat, embed, search)
			run := func(id string) model.Result {
				t.Helper()
				res, err := runner.Run(ctx, model.Request{TenantID: tc.tenant, UserID: "test", ConversationID: id, Query: q})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					cache.Del(ctx, "mem:ent:"+id, "mem:hist:"+id)
					db.Exec("DELETE FROM tool_call_log WHERE trace_id=?", res.TraceID)
					for _, table := range []string{"agent_trace", "token_usage", "ticket"} {
						db.Exec("DELETE FROM "+table+" WHERE conversation_id=?", id)
					}
				})
				var tokens int
				if e := db.QueryRow("SELECT COALESCE(SUM(total_tokens),0) FROM token_usage WHERE conversation_id=?", id).Scan(&tokens); e != nil || tokens != res.TotalTokens {
					t.Errorf("tokens %d %v", tokens, e)
				}
				var steps string
				if e := db.QueryRow("SELECT GROUP_CONCAT(agent_name ORDER BY step_order) FROM agent_trace WHERE trace_id=?", res.TraceID).Scan(&steps); e != nil || steps == "" {
					t.Errorf("trace %s %v", steps, e)
				}
				if tc.intent == "rate_limit" && !strings.Contains(steps, "api_diagnostic,billing") {
					t.Errorf("unordered trace %s", steps)
				}
				return res
			}
			r := run(conv)
			if r.Intent != tc.intent || r.NeedHuman != tc.human || (r.TicketID != "") != tc.ticket || r.NeedClarify != tc.clarify || r.TotalTokens != tc.tokens || strings.Contains(fmt.Sprint(r.Card, r.Answer), "13912345678") {
				t.Fatalf("%+v", r)
			}
			if strings.Contains(tc.q, "8842") && (len(r.Citations) != 1 || r.Citations[0].Score != 1 || r.Citations[0].Section != "AUTH_KEY_EXPIRED") {
				t.Fatal(r.Citations)
			}
			if tc.q == "文档" {
				if cached := run("test_" + uuid.NewString()); !cached.FromCache || cached.TotalTokens != 0 || cached.Answer != r.Answer {
					t.Fatal(cached)
				}
			}
			if tc.q == "无命中" && !strings.Contains(r.Answer, "转接人工") {
				t.Fatal(r.Answer)
			}
		})
	}
}

// TestConcurrentFollowups 让两个租户共用编译后的图并发追问，验证旧版会话记录可读取，实体和追踪标识互不串用。
func TestConcurrentFollowups(t *testing.T) {
	url, dsn := os.Getenv("DEVSUPPORT_TEST_REDIS_URL"), os.Getenv("DEVSUPPORT_TEST_MYSQL_DSN")
	if url == "" || dsn == "" {
		t.Skip("requires isolated seeded MySQL and Redis")
	}
	opts, e := redis.ParseURL(url)
	if e != nil {
		t.Fatal(e)
	}
	cache := redis.NewClient(opts)
	defer cache.Close()
	db, e := sql.Open("mysql", dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	ctx := t.Context()
	q := "继续诊断 " + uuid.NewString()
	key := fmt.Sprintf("routecache:%x", md5.Sum([]byte(q)))
	// 预置与历史冲突的首轮路由，追问必须跳过该缓存。
	if err := cache.Set(ctx, key, `{"intent":"ticket","confidence":1,"entities":{},"route":["ticket"]}`, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	defer cache.Del(ctx, key)
	chat := func(ctx context.Context, task string, m []model.Message, temp float64) (string, int, error) {
		if task == "intent" && len(m) == 3 && strings.Contains(m[1].Content, "user: 上一次") {
			return `{"intent":"api_error","confidence":0.99,"entities":{"request_id":""}}`, 1, nil
		}
		if task == "diagnose" {
			for _, code := range []string{"AUTH_KEY_EXPIRED", "SIGN_INVALID"} {
				if strings.Contains(m[1].Content, code) {
					return fmt.Sprintf(`{"conclusion":"%s"}`, code), 2, nil
				}
			}
		}
		return "", 0, fmt.Errorf("unexpected task or input %s", task)
	}
	cfg := &config.Config{IntentConfidenceThreshold: .6, ToolTimeout: time.Second}
	runner := New(db, cache, cfg, chat, nil, nil)
	var wg sync.WaitGroup
	traces := make(chan string, 6)
	for i := 0; i < 6; i++ {
		tenant, request, code := "t_acme", "req_20260615_8842", "AUTH_KEY_EXPIRED"
		if i%2 == 1 {
			tenant, request, code = "t_initech", "req_20260613_3302", "SIGN_INVALID"
		}
		id := "test_" + uuid.NewString()
		wg.Go(func() {
			defer cache.Del(ctx, "mem:hist:"+id, "mem:ent:"+id)
			defer db.Exec("DELETE FROM token_usage WHERE conversation_id=?", id)
			defer db.Exec("DELETE FROM agent_trace WHERE conversation_id=?", id)
			defer db.Exec("DELETE FROM ticket WHERE conversation_id=?", id)
			if err := cache.RPush(ctx, "mem:hist:"+id, `{"role":"user","content":"上一次"}`).Err(); err != nil {
				t.Error(err)
				return
			}
			if err := cache.Set(ctx, "mem:ent:"+id, fmt.Sprintf(`{"request_id":"%s"}`, request), time.Hour).Err(); err != nil {
				t.Error(err)
				return
			}
			out, err := runner.Run(ctx, model.Request{TenantID: tenant, UserID: "test", ConversationID: id, Query: q})
			defer db.Exec("DELETE FROM tool_call_log WHERE trace_id=?", out.TraceID)
			if err != nil || !strings.Contains(out.Answer, code) || out.Entities["request_id"] != request || out.TotalTokens != 3 || out.TicketID != "" {
				t.Errorf("%s shared turn state: %+v err=%v", tenant, out, err)
			}
			traces <- out.TraceID
		})
	}
	wg.Wait()
	close(traces)
	seen := map[string]bool{}
	for id := range traces {
		if seen[id] || id == "" {
			t.Errorf("bad trace id %q", id)
		}
		seen[id] = true
	}
}
