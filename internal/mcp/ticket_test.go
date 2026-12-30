package mcp

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

// ticketTestDB 连接隔离测试库，为每个用例分配追踪标识并在结束后清理工单和日志。
func ticketTestDB(t *testing.T) (*sql.DB, Scope, Data) {
	t.Helper()
	dsn := os.Getenv("DEVSUPPORT_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set DEVSUPPORT_TEST_MYSQL_DSN to an isolated schema")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	id := "retry_" + uuid.NewString()
	t.Cleanup(func() {
		defer db.Close()
		if _, e := db.Exec("DELETE FROM tool_call_log WHERE trace_id=?", id); e != nil {
			t.Error(e)
		}
		if _, e := db.Exec("DELETE FROM ticket WHERE conversation_id=?", id); e != nil {
			t.Error(e)
		}
	})
	return db, Scope{TenantID: "test", TraceID: id}, Data{"title": "测试建单", "priority": "P1", "user_id": "u_test", "conversation_id": id}
}

// TestLostTicketResponse 模拟提交响应丢失以及成功返回时恰好超时，验证只生成一张工单和一条成功日志。
func TestLostTicketResponse(t *testing.T) {
	for _, lost := range []bool{true, false} {
		name := "returned success races deadline"
		if lost {
			name = "commit acknowledgement lost"
		}
		t.Run(name, func(t *testing.T) {
			db, scope, args := ticketTestDB(t)
			r := New(db, 200*time.Millisecond, func(v string) string { return v })
			var committed string
			for i := range r.tools {
				if r.tools[i].name != "create_ticket" {
					continue
				}
				create := r.tools[i].run
				r.tools[i].run = func(ctx context.Context, s Scope, a Data) (Data, error) {
					data, err := create(ctx, s, a)
					if err != nil || committed != "" {
						return data, err
					}
					committed = data["ticket_id"].(string)
					<-ctx.Done()
					if lost {
						return nil, ctx.Err()
					}
					return data, nil
				}
			}
			out, err := r.Execute(t.Context(), scope, "create_ticket", args)
			if err != nil {
				t.Fatal(err)
			}
			var tickets, logs int
			var actual, status, loggedID string
			if err = db.QueryRow("SELECT COUNT(*),MIN(ticket_id) FROM ticket WHERE conversation_id=?", scope.TraceID).Scan(&tickets, &actual); err != nil {
				t.Fatal(err)
			}
			if err = db.QueryRow(`SELECT COUNT(*),MIN(status),MIN(JSON_UNQUOTE(JSON_EXTRACT(result_summary,'$.ticket_id')))
 FROM tool_call_log WHERE trace_id=? AND tool_name='create_ticket'`, scope.TraceID).Scan(&logs, &status, &loggedID); err != nil {
				t.Fatal(err)
			}
			if tickets != 1 || logs != 1 || status != "ok" || actual != committed || loggedID != committed || out["ticket_id"] != committed || out["priority"] != "P1" {
				t.Fatalf("committed=%s returned=%v tickets=%d persisted=%s logs=%d status=%s logged=%s", committed, out, tickets, actual, logs, status, loggedID)
			}
		})
	}
}

// TestSeparateExecutionsAreIndependent 验证同一追踪标识下两次参数相同的独立建单使用不同工单号。
func TestSeparateExecutionsAreIndependent(t *testing.T) {
	db, scope, args := ticketTestDB(t)
	r := New(db, time.Second, func(v string) string { return v })
	first, err := r.Execute(t.Context(), scope, "create_ticket", args)
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.Execute(t.Context(), scope, "create_ticket", args)
	if err != nil {
		t.Fatal(err)
	}
	if first["ticket_id"] == second["ticket_id"] {
		t.Errorf("unrelated writes shared ID: %v", first)
	}
}

// TestUnconfirmedTimeoutStillRetries 验证首次写入前超时时重试会复用原先分配的工单号。
func TestUnconfirmedTimeoutStillRetries(t *testing.T) {
	db, scope, args := ticketTestDB(t)
	r := New(db, time.Second, func(v string) string { return v })
	var attempts int
	var originalID string
	for i := range r.tools {
		if r.tools[i].name != "create_ticket" {
			continue
		}
		create := r.tools[i].run
		r.tools[i].run = func(ctx context.Context, s Scope, a Data) (Data, error) {
			attempts++
			if attempts == 1 {
				originalID = s.ticket.id
				return nil, context.DeadlineExceeded
			}
			return create(ctx, s, a)
		}
	}
	out, err := r.Execute(t.Context(), scope, "create_ticket", args)
	if err != nil || out["ticket_id"] != originalID || attempts != 2 {
		t.Fatal(attempts, out, err)
	}
}

// TestTicketCollisionDoesNotClaimOldWrite 验证工单号冲突时，即使租户、会话、用户和参数相同也不能认领旧记录。
func TestTicketCollisionDoesNotClaimOldWrite(t *testing.T) {
	db, scope, args := ticketTestDB(t)
	r := New(db, time.Second, func(v string) string { return v })
	prior, err := r.Execute(t.Context(), scope, "create_ticket", args)
	if err != nil {
		t.Fatal(err)
	}
	var attempts int
	for i := range r.tools {
		if r.tools[i].name != "create_ticket" {
			continue
		}
		insert := r.tools[i].run
		r.tools[i].run = func(ctx context.Context, s Scope, a Data) (Data, error) {
			attempts++
			// 强制复用已提交的工单号，将插入失败伪装成超时以检验核实逻辑。
			s.ticket.id = prior["ticket_id"].(string)
			out, err := insert(ctx, s, a)
			if err != nil {
				return nil, context.DeadlineExceeded
			}
			return out, err
		}
	}
	out, err := r.Execute(t.Context(), scope, "create_ticket", args)
	if err == nil || out != nil || attempts != 2 {
		t.Fatal("claimed colliding ID", out, err, attempts)
	}
	var n int
	if err = db.QueryRow("SELECT COUNT(*) FROM ticket WHERE conversation_id=?", scope.TraceID).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
