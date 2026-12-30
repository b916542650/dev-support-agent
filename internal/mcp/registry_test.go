package mcp

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
)

// TestRestrictedTools 检查工具列表的风险过滤，并验证外部调用不能执行高风险或未知工具。
func TestRestrictedTools(t *testing.T) {
	r := New(nil, time.Second, strings.ToUpper)
	if len(r.OpenAITools(false)) != 8 || len(r.OpenAITools(true)) != 11 {
		t.Fatal("wrong number of functions")
	}
	for _, name := range []string{"refund", "reset_api_key", "change_plan", "missing"} {
		if _, err := r.Execute(t.Context(), Scope{}, name, nil); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}

// TestRetryAndTimeout 验证单次超时后可以重试，父上下文取消后不再调用工具。
func TestRetryAndTimeout(t *testing.T) {
	var calls int
	fn := func(ctx context.Context, s Scope, a Data) (Data, error) {
		calls++
		if calls == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return Data{"found": true}, nil
	}
	data, err := invoke(t.Context(), fn, Scope{}, nil, time.Millisecond, 1)
	if err != nil || data["found"] != true || calls != 2 {
		t.Fatal(data, err, calls)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = invoke(ctx, fn, Scope{}, nil, time.Second, 1); !errors.Is(err, context.Canceled) || calls != 2 {
		t.Fatal(err, calls)
	}
}

// TestSeededTools 在预置数据的隔离库中验证查询、建单、跨租户访问限制和日志脱敏。
func TestSeededTools(t *testing.T) {
	dsn := os.Getenv("DEVSUPPORT_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set DEVSUPPORT_TEST_MYSQL_DSN to an isolated seeded schema")
	}
	db, e := sql.Open("mysql", dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	ctx := t.Context()
	id := "test_" + uuid.NewString()
	defer db.Exec("DELETE FROM tool_call_log WHERE trace_id=?", id)
	defer db.Exec("DELETE FROM ticket WHERE conversation_id=?", id)
	r := New(db, time.Second, func(v string) string { return strings.ReplaceAll(v, "private", "MASKED") })
	s := Scope{TenantID: "t_acme", TraceID: id}
	run := func(name string, a Data) Data {
		t.Helper()
		out, err := r.Execute(ctx, s, name, a)
		if err != nil {
			t.Fatal(name, err)
		}
		return out
	}
	req := Data{"request_id": "req_20260615_8842"}
	got := run("query_call_log", req)
	if got["http_status"] != 401 || got["error_code"] != "AUTH_KEY_EXPIRED" {
		t.Fatal(got)
	}
	if keys := run("query_apikey_status", Data{"app_id": got["app_id"]}); keys["found"] != true {
		t.Fatal(keys)
	}
	for _, name := range []string{"query_plan", "query_usage", "query_bill"} {
		if out := run(name, Data{"month": "2026-06"}); out["found"] != true {
			t.Error(name, out)
		}
	}
	ticket := run("create_ticket", Data{"title": "private", "conversation_id": id})
	if !strings.HasPrefix(ticket["ticket_id"].(string), "tk_20260615_") {
		t.Fatal(ticket)
	}
	if data := run("query_ticket", ticket); data["title"] != "private" {
		t.Fatal(data)
	}
	s.TenantID = "t_globex"
	if data := run("query_ticket", ticket); data["found"] != false {
		t.Fatal(data)
	}
	if data := run("query_call_log", req); data["found"] != false {
		t.Fatal(data)
	}
	if stats := run("query_recent_call_stats", Data{"endpoint": "/v1/risk/score", "minutes": 60}); stats["rate_limited_count"] != 18 {
		t.Fatal(stats)
	}
	s.IsInternal = true
	if data := run("query_ticket", ticket); data["found"] != true {
		t.Fatal(data)
	}
	if data := run("refund", Data{}); data["blocked"] != true {
		t.Fatal(data)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM tool_call_log WHERE trace_id=? AND (args_summary LIKE '%private%' OR result_summary LIKE '%private%')", id).Scan(&count); err != nil || count != 0 {
		t.Fatal(err, count)
	}
}

// TestDemoExpiry 核对演示日零点前后的过期判定以及无到期时间的情况。
func TestDemoExpiry(t *testing.T) {
	for _, tc := range []struct {
		expiration string
		want       bool
	}{
		{"", false}, {"2026-06-14T23:59:59", true}, {"2026-06-15T00:00:00", false}, {"2026-06-15T00:00:01", false},
	} {
		var expiration sql.NullTime
		if tc.expiration != "" {
			at, err := time.ParseInLocation("2006-01-02T15:04:05", tc.expiration, time.FixedZone("UTC+8", 8*3600))
			if err != nil {
				t.Fatal(err)
			}
			expiration = sql.NullTime{Time: at, Valid: true}
		}
		if got := expiredAtDemoDate(expiration); got != tc.want {
			t.Errorf("%v expired %t", tc.expiration, got)
		}
	}
}

// TestRateLimitRatio 验证限流占比在零调用、全限流和舍入边界处的结果。
func TestRateLimitRatio(t *testing.T) {
	for _, tc := range []struct {
		limited, total int
		want           float64
	}{
		{1, 80, .013}, {1, 16, .062}, {1, 3, .333}, {0, 0, 0}, {80, 80, 1},
	} {
		if got := rateLimitRatio(tc.limited, tc.total); got != tc.want {
			t.Errorf("rate limit ratio %d/%d = %v, want %v", tc.limited, tc.total, got, tc.want)
		}
	}
}
