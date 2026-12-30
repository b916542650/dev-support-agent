package memory

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/csv"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// demoLogs 固定保存原脚本生成的 1,261 条调用记录，其中 21 条对应预设诊断场景。
// 直接复用这些记录，确保请求编号、限流分布和统计结果可重复验证。
//
//go:embed seed_logs.csv
var demoLogs string

// Seed 在同一事务内清空并重写 10 张演示业务表。任一批次失败时回滚本次替换。
func Seed(ctx context.Context, db *sql.DB) error {
	// 提前为每个演示账号独立生成带盐哈希，缩短删除旧数据后持有数据库锁的时间。
	users := make([][]any, len(demoAccounts))
	for i, account := range demoAccounts {
		hash, err := bcrypt.GenerateFromPassword([]byte("password123"), 12)
		if err != nil {
			return err
		}
		users[i] = append(append([]any{}, account...), string(hash))
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 按外键依赖先清理调用日志、密钥等记录，最后清理租户和套餐。
	for _, name := range strings.Fields("api_call_log api_key app api_endpoint error_code invoice usage_record user tenant plan") {
		if _, err = tx.ExecContext(ctx, "DELETE FROM `"+name+"`"); err != nil {
			return fmt.Errorf("clear %s: %w", name, err)
		}
	}
	// 各组的列顺序与演示数据逐项对应。先写入被引用的基础数据，再写业务记录。
	groups := []struct {
		insert string
		data   [][]any
	}{
		{"INSERT INTO plan (id,name,qps_limit,monthly_quota,price_per_call,overage_price_per_call) VALUES (?,?,?,?,?,?)", demoPlans},
		{"INSERT INTO tenant (id,name,plan_id,created_at) VALUES (?,?,?,UTC_TIMESTAMP())", demoTenants},
		{"INSERT INTO user (id,tenant_id,username,`role`,display_name,password_hash,created_at) VALUES (?,?,?,?,?,?,UTC_TIMESTAMP())", users},
		{"INSERT INTO app (id,tenant_id,name,created_at) VALUES (?,?,?,UTC_TIMESTAMP())", demoApps},
		{"INSERT INTO api_key (id,app_id,tenant_id,key_masked,status,expire_at,created_at) VALUES (?,?,?,?,?,?,UTC_TIMESTAMP())", demoKeys},
		{"INSERT INTO api_endpoint (id,product,path,name) VALUES (?,?,?,?)", demoEndpoints},
		{"INSERT INTO error_code (code,name,http_status,cause,fix_steps) VALUES (?,?,?,?,?)", demoErrors},
		{"INSERT INTO usage_record (tenant_id,month,call_count,overage_count) VALUES (?,?,?,?)", demoUsage},
		{"INSERT INTO invoice (id,tenant_id,month,items,amount,status) VALUES (?,?,?,?,?,?)", demoInvoices},
	}
	for _, g := range groups {
		for _, row := range g.data {
			if _, err = tx.ExecContext(ctx, g.insert, row...); err != nil {
				return fmt.Errorf("demo record %v: %w", row[0], err)
			}
		}
	}
	if err = seedLogs(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// seedLogs 在演示数据事务内复用同一条预编译语句，将 CSV 中的空错误码恢复为 SQL NULL。
func seedLogs(ctx context.Context, tx *sql.Tx) error {
	reader := csv.NewReader(strings.NewReader(demoLogs))
	// 首行是列名，后续每行对应一条原始调用。
	if _, err := reader.Read(); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO api_call_log (request_id,tenant_id,app_id,api_key_id,endpoint,http_status,error_code,latency_ms,client_ip,created_at) VALUES (?,?,?,?,?,?,NULLIF(?,''),?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for {
		r, err := reader.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err = stmt.ExecContext(ctx, r[0], r[1], r[2], r[3], r[4], r[5], r[6], r[7], r[8], r[9]); err != nil {
			return fmt.Errorf("demo log %s: %w", r[0], err)
		}
	}
}
