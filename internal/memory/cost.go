package memory

import (
	"context"
	"database/sql"
	"time"
)

// RecordCost 按租户和会话登记本轮模型用量，没有消耗时不新增记录。
// 一轮可能调用多个模型，沿用 mixed 标记，只登记可核实的总量。
func (t *Trace) RecordCost(ctx context.Context, db *sql.DB) error {
	if t.TotalTokens <= 0 {
		return nil
	}
	_, err := db.ExecContext(ctx, `INSERT INTO token_usage
 (tenant_id,conversation_id,model,prompt_tokens,completion_tokens,total_tokens,created_at)
 VALUES(?,?,'mixed',0,0,?,?)`, t.TenantID, t.ConversationID, t.TotalTokens, time.Now().UTC())
	return err
}
