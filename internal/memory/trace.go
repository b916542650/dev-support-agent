package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Step 记录一个处理阶段的输入输出摘要、耗时和执行结果。
type Step struct {
	Agent, Input, Output string        // 执行阶段名称及其输入、输出摘要
	Duration             time.Duration // 阶段实际耗时，入库时转换为毫秒
	Tokens               int           // 此阶段上报的模型用量
	Docs                 []string      // 命中文档的标题列表
	Err                  error         // 非空时将本阶段标记为失败并保存错误信息
}

// Trace 收集一次对话的执行过程，同一会话中的每次追问都会生成新链路。
type Trace struct {
	ID                       string // 本轮链路标识，工具日志也使用此值
	TenantID, ConversationID string // 用于按租户和会话追溯本轮执行过程
	TotalTokens              int    // 已追加阶段的累计用量
	steps                    []Step // 按编排顺序保存，写入时生成从 1 开始的序号
}

// NewTrace 生成带 trace_ 前缀和 16 位随机十六进制字符的链路标识。
func NewTrace(tenant, conversation string) *Trace {
	return &Trace{ID: "trace_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16], TenantID: tenant, ConversationID: conversation}
}

// Add 追加阶段并累计用量。并行分支由编排器汇合后依次写入，避免并发修改同一切片。
func (t *Trace) Add(s Step) {
	t.TotalTokens += s.Tokens
	t.steps = append(t.steps, s)
}

// Truncate 按字符数截取摘要，使用字符边界对应的字节位置切片，避免截断中文编码。
func Truncate(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// Persist 在同一个事务中写入本轮所有阶段，工作台按步骤序号还原执行过程。
func (t *Trace) Persist(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, s := range t.steps {
		// 即使没有命中文档，也要写入 JSON 空数组，保持链路接口的字段类型稳定。
		if s.Docs == nil {
			s.Docs = []string{}
		}
		docs, err := json.Marshal(s.Docs)
		if err != nil {
			return err
		}
		status := "ok"
		var msg any
		if s.Err != nil {
			status = "error"
			msg = s.Err.Error()
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_trace
 (trace_id,conversation_id,tenant_id,agent_name,step_order,input_summary,output_summary,
 status,duration_ms,token_usage,hit_docs,error_message,created_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, t.ID, t.ConversationID, t.TenantID, s.Agent, i+1, Truncate(s.Input, 500), Truncate(s.Output, 500),
			status, s.Duration.Milliseconds(), s.Tokens, string(docs), msg, time.Now().UTC())
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
