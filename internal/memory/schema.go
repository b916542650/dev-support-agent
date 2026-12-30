package memory

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
)

// InitSchema 供 init-db 补建业务表。只有显式指定重建时才删除现有表及其中的数据。
func InitSchema(ctx context.Context, db *sql.DB, path string, recreate bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// 初始化文件按分号分隔，每条语句必须直接以预期的建表语句开头，注释中也要避免使用英文分号。
	schema := strings.Split(strings.TrimSuffix(strings.TrimSpace(string(data)), ";"), ";")
	tables := strings.Fields("agent_trace api_call_log api_endpoint audit_log conversation error_code feedback invoice knowledge_document plan ticket token_usage tool_call_log usage_record message tenant app user api_key")
	if len(schema) != len(tables) {
		return fmt.Errorf("%s: expected %d tables", path, len(tables))
	}
	// MySQL 建表和删表会隐式提交，先核对全部表名及依赖顺序，避免删表后才发现脚本不匹配。
	for i, name := range tables {
		if !strings.HasPrefix(strings.TrimSpace(schema[i]), "CREATE TABLE IF NOT EXISTS "+name+" (") {
			return fmt.Errorf("%s: missing table %s or unexpected DDL order", path, name)
		}
	}
	if recreate {
		// 先删除引用其他表的子表，再删除被引用的父表。创建时使用相反顺序。
		for i := len(tables) - 1; i >= 0; i-- {
			if _, err = db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+tables[i]+"`"); err != nil {
				return fmt.Errorf("drop %s: %w", tables[i], err)
			}
		}
	}
	for i, stmt := range schema {
		if _, err = db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create %s: %w", tables[i], err)
		}
	}
	return nil
}
