package memory

import (
	"context"
	"database/sql"
	_ "github.com/go-sql-driver/mysql"
	"os"
	"testing"
)

// TestSchemaAndSeedInEmptyTestDB 仅在显式指定的空库中验证建表和演示数据，测试结束后保留数据。
func TestSchemaAndSeedInEmptyTestDB(t *testing.T) {
	dsn := os.Getenv("DEVSUPPORT_EMPTY_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set DEVSUPPORT_EMPTY_MYSQL_DSN to an empty, disposable schema")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err = db.QueryRow("SELECT count(*) FROM information_schema.tables WHERE table_schema=database()").Scan(&n); err != nil || n != 0 {
		t.Fatalf("requires empty DB, tables=%d err=%v", n, err)
	}
	ctx := context.Background()
	// 连续补建两次，验证已有表不会阻止命令再次执行。
	for i := 0; i < 2; i++ {
		if err := InitSchema(ctx, db, "../../init.sql", false); err != nil {
			t.Fatal(err)
		}
	}
	if err := Seed(ctx, db); err != nil {
		t.Fatal(err)
	}
	// 除表数和账号数外，还要核对限流次数、账单金额和指定请求的鉴权失败状态。
	for q, want := range map[string]int{
		"SELECT count(*) FROM information_schema.tables WHERE table_schema=database()": 19,
		"SELECT count(*) FROM user": 8,
		"SELECT count(*) FROM api_call_log WHERE request_id LIKE 'req\\_20260615\\_90__' AND http_status=429": 18,
		"SELECT amount FROM invoice WHERE id='inv_t_acme_202606'":                                             3720,
		"SELECT http_status FROM api_call_log WHERE request_id='req_20260615_8842'":                           401,
	} {
		if err = db.QueryRow(q).Scan(&n); err != nil || n != want {
			t.Errorf("query %s got %d, want %d: %v", q, n, want, err)
		}
	}
}
