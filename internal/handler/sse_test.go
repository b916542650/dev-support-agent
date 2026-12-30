package handler

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dev-support-agent/internal/auth"
	"dev-support-agent/internal/config"
	"dev-support-agent/internal/model"
)

// fixtureDB 模拟数据库连接与事务，记录事件流开始前的写入并支持注入失败。
type fixtureDB struct {
	role, tenant         string // 分别指定登录用户的角色和目标会话的租户
	transferred, missing bool   // 分别模拟会话已转人工和登录用户不存在
	blankTenant          bool
	writes               []string
	args                 [][]driver.NamedValue
	commits, rollbacks   int
	failAction           string // 触发写入失败的 SQL 片段
}

// Connect 将当前测试对象作为数据库连接返回。
func (d *fixtureDB) Connect(context.Context) (driver.Conn, error) { return d, nil }

// Driver 满足连接器接口，测试直接使用连接器而无需注册驱动。
func (d *fixtureDB) Driver() driver.Driver { return nil }

// Prepare 拒绝预编译语句，确保测试使用直接查询或写入。
func (d *fixtureDB) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("no prepared statements")
}

// Close 结束模拟连接，无需释放外部资源。
func (d *fixtureDB) Close() error { return nil }

// Begin 复用当前连接记录模拟事务的提交和回滚。
func (d *fixtureDB) Begin() (driver.Tx, error) { return d, nil }

// Commit 累计提交次数，供测试核对事务是否成功。
func (d *fixtureDB) Commit() error { d.commits++; return nil }

// Rollback 累计回滚次数，供测试核对失败路径。
func (d *fixtureDB) Rollback() error { d.rollbacks++; return nil }

// ExecContext 记录写入语句和参数，在命中指定片段时模拟数据库错误。
func (d *fixtureDB) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	d.writes = append(d.writes, q)
	d.args = append(d.args, args)
	if d.failAction != "" && strings.Contains(q, d.failAction) {
		return nil, errors.New("fixture write error")
	}
	return driver.RowsAffected(1), nil
}

// fixtureRows 模拟最多包含一行数据的查询结果。
type fixtureRows struct{ values []driver.Value }

// Columns 按模拟记录的字段数生成列名占位符。
func (r *fixtureRows) Columns() []string { return make([]string, len(r.values)) }

// Close 结束模拟结果集，无需释放数据库游标。
func (r *fixtureRows) Close() error { return nil }

// Next 复制唯一一行数据，记录耗尽后返回 io.EOF。
func (r *fixtureRows) Next(dest []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(dest, r.values)
	r.values = nil
	return nil
}

// QueryContext 按查询内容返回预设用户、会话或空工单列表，拒绝未预期的查询。
func (d *fixtureDB) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "FROM user u"):
		if d.missing {
			return &fixtureRows{}, nil
		}
		tenant := "t1"
		if d.blankTenant {
			tenant = ""
		}
		return &fixtureRows{[]driver.Value{"u1", "dev", "工程师", d.role, tenant, "甲公司"}}, nil
	case strings.Contains(q, "FROM conversation WHERE id="):
		return &fixtureRows{[]driver.Value{"conv_1", d.tenant, "active", nil, d.transferred, nil}}, nil
	case strings.Contains(q, "FROM ticket WHERE tenant_id=?") && len(args) == 1 && args[0].Value == "":
		return &fixtureRows{}, nil
	}
	return nil, fmt.Errorf("unexpected query: %s %v", q, args)
}

// runFunc 将测试函数适配为问答执行器。
type runFunc func(context.Context, model.Request) (model.Result, error)

// Run 把上下文和问答请求交给测试指定的函数。
func (f runFunc) Run(c context.Context, r model.Request) (model.Result, error) { return f(c, r) }

// server 创建使用模拟数据库的服务，并签发携带旧角色和租户的测试令牌。
func (d *fixtureDB) server(t *testing.T, runner model.Runner) (*server, string) {
	t.Helper()
	db := sql.OpenDB(d)
	t.Cleanup(func() { db.Close() })
	cfg := &config.Config{JWTAlgorithm: "HS256", JWTExpireMinutes: 5, JWTSecret: "fixture-secret", KnowledgeDir: "../../data/knowledge"}
	token, err := auth.Sign(cfg, auth.User{ID: "u1", TenantID: "t0", Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	return NewServer(db, cfg, runner, nil, nil, func(s string) string { return strings.ReplaceAll(s, "secret", "***") }).(*server), token
}

// TestCurrentRoleAndTenant 验证当前数据库记录决定访问权限，账号删除后原令牌无法继续使用。
func TestCurrentRoleAndTenant(t *testing.T) {
	d := &fixtureDB{role: "customer_admin", tenant: "t2"}
	h, token := d.server(t, nil)
	checkResponse(t, perform(h, "GET", "/api/auth/me", "", token), 200, `{"user_id":"u1","username":"dev","display_name":"工程师","role":"customer_admin","tenant_id":"t1","tenant_name":"甲公司"}`)
	checkResponse(t, perform(h, "GET", "/api/metrics", "", token), 403, `{"detail":"需要技术支持或管理员权限"}`)
	checkResponse(t, perform(h, "GET", "/api/conversations/conv_1", "", token), 403, `{"detail":"无权访问其它租户数据"}`)
	d.missing = true
	checkResponse(t, perform(h, "GET", "/api/auth/me", "", token), 401, `{"detail":"用户不存在"}`)
}

// TestChatEventsAndStorage 核对人工和自动答复的写入顺序、事件内容以及多字节字符和换行的分片。
func TestChatEventsAndStorage(t *testing.T) {
	for _, human := range []bool{true, false} {
		d := &fixtureDB{role: "customer_dev", tenant: "t1", transferred: human}
		called := false
		// 让表情落在第一个分片的末尾，下一片以换行开头。
		answer := strings.Repeat("测", 17) + "🙂\n终"
		h, token := d.server(t, runFunc(func(_ context.Context, r model.Request) (model.Result, error) {
			called = true
			if len(d.writes) != 1 || r.TenantID != "t1" || r.ConversationID != "conv_1" || r.Query != "请求" {
				t.Fatal(d.writes, r)
			}
			return model.Result{Answer: answer, Intent: "doc_qa", TraceID: "tr1", NeedClarify: true}, nil
		}))
		w := perform(h, "POST", "/api/chat", `{"message":"请求","conversation_id":"conv_1"}`, token)
		if w.Code != 200 || !w.Flushed || called == human || !strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
			t.Fatal(w, called)
		}
		events := strings.Split(strings.TrimSuffix(w.Body.String(), "\r\n\r\n"), "\r\n\r\n")
		var meta, done object
		if json.Unmarshal([]byte(strings.TrimPrefix(events[0], "event: meta\r\ndata: ")), &meta) != nil || json.Unmarshal([]byte(strings.TrimPrefix(events[len(events)-1], "event: done\r\ndata: ")), &done) != nil {
			t.Fatal(events)
		}
		if human {
			if len(d.writes) != 1 || meta["intent"] != "human" || meta["trace_id"] != nil || done["human_mode"] != true || len(done) != 1 || meta["message_id"] != d.args[0][0].Value {
				t.Fatal(d.writes, meta, done)
			}
		} else {
			if len(events) != 4 || events[1] != "event: token\r\ndata: "+strings.Repeat("测", 17)+"🙂" || events[2] != "event: token\r\ndata: \r\ndata: 终" || done["answer"] != answer || done["need_clarify"] != true || done["ticket_id"] != nil || len(d.writes) != 3 || meta["message_id"] != d.args[1][0].Value || d.commits != 1 {
				t.Fatal(events, d.writes, d.commits)
			}
		}
	}
}

// TestAuditFailureRollsBack 验证人工回复先脱敏，审计写入失败时整个事务回滚。
func TestAuditFailureRollsBack(t *testing.T) {
	d := &fixtureDB{role: "support", tenant: "t1", failAction: "audit_log"}
	h, token := d.server(t, nil)
	w := perform(h, "POST", "/api/workbench/conversations/conv_1/reply", `{"content":"secret"}`, token)
	if w.Code != 500 || d.rollbacks != 1 || d.commits != 0 || !strings.Contains(fmt.Sprint(d.args), "***") {
		t.Fatal(w, d)
	}
}

// TestCanceledStream 验证已取消的请求会立即停止发送长答复。
func TestCanceledStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	stream := eventStream{answer: strings.Repeat("跨", 1000), chunk: 12}
	stream.send(ctx, httptest.NewRecorder())
	if time.Since(start) > time.Second {
		t.Fatal("cancelled stream kept sending")
	}
}

// TestForeignChatCreatesNewConversation 验证传入其他租户的会话标识时会在本租户新建会话，且不继承接管状态。
func TestForeignChatCreatesNewConversation(t *testing.T) {
	d := &fixtureDB{role: "customer_dev", tenant: "t_other", transferred: true}
	h, token := d.server(t, runFunc(func(_ context.Context, r model.Request) (model.Result, error) {
		if r.TenantID != "t1" || r.IsInternal || r.ConversationID == "conv_1" || !strings.HasPrefix(r.ConversationID, "conv_") {
			t.Fatal(r)
		}
		return model.Result{Answer: "ok"}, nil
	}))
	w := perform(h, "POST", "/api/chat", `{"message":"秘密","conversation_id":"conv_1"}`, token)
	if w.Code != 200 || len(d.writes) != 4 || !strings.Contains(d.writes[0], "INSERT INTO conversation") || strings.Contains(w.Body.String(), `"human_mode"`) {
		t.Fatal(w, d.writes)
	}
}

// TestCustomerTicketScopeIsMandatory 验证客户租户标识为空时，工单查询仍保留租户限制。
func TestCustomerTicketScopeIsMandatory(t *testing.T) {
	d := &fixtureDB{role: "customer_dev", blankTenant: true}
	h, token := d.server(t, nil)
	checkResponse(t, perform(h, "GET", "/api/tickets", "", token), 200, `{"tickets":[]}`)
}

// disconnectDuringGeneration 模拟生成中途断线，检查本轮处理仍有独立的截止时间且不再向客户端发送事件。
func disconnectDuringGeneration(t *testing.T, h *server, token, convID string) {
	t.Helper()
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	original := h.runner
	defer func() { h.runner = original }()
	h.runner = runFunc(func(turn context.Context, q model.Request) (model.Result, error) {
		disconnect()
		if _, bounded := turn.Deadline(); !bounded || turn.Err() != nil {
			t.Errorf("turn after disconnect: bounded=%t, err=%v", bounded, turn.Err())
		}
		return model.Result{Intent: "doc_qa", Answer: "断线后完成", TraceID: "tr_disconnect"}, nil
	})
	r := httptest.NewRequestWithContext(ctx, "POST", "/api/chat", strings.NewReader(fmt.Sprintf(`{"message":"断线测试","conversation_id":%q}`, convID)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if ctx.Err() == nil || w.Flushed || w.Body.Len() != 0 {
		t.Errorf("stream after disconnect: %v", w)
	}
}

// TestDisconnectDuringGeneration 验证生成期间断线后，助手答复和会话更新仍能一同提交。
func TestDisconnectDuringGeneration(t *testing.T) {
	d := &fixtureDB{role: "customer_dev", tenant: "t1"}
	h, token := d.server(t, nil)
	disconnectDuringGeneration(t, h, token, "conv_1")
	if len(d.writes) != 3 || d.commits != 1 {
		t.Fatalf("writes=%v commits=%d", d.writes, d.commits)
	}
}
