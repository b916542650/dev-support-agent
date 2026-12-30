package agent

import (
	"context"
	"database/sql"
	"fmt"
	"sync"

	"dev-support-agent/internal/mcp"
	"dev-support-agent/internal/model"
)

// errorDocument 优先精确查询错误码手册，无对应记录时再检索文档，数据库异常直接返回。
func (a Specialists) errorDocument(ctx context.Context, query, code string) (Output, error) {
	if code != "" {
		var canonical, name, cause, steps string
		err := a.DB.QueryRowContext(ctx, "SELECT code,name,cause,fix_steps FROM error_code WHERE code=?", code).Scan(&canonical, &name, &cause, &steps)
		if err == nil {
			return Output{Answer: fmt.Sprintf("%s（%s）：%s 处理步骤：%s", canonical, name, cause, steps),
				Citations: []model.Citation{{Index: 1, DocTitle: "错误码手册", Section: canonical, Version: "v1", Score: 1}}}, nil
		}
		if err != sql.ErrNoRows {
			return Output{}, err
		}
		query = code + " 含义、原因与处理步骤"
	}
	return a.Document(ctx, query, code, nil)
}

// Diagnose 结合调用日志、密钥状态、近期统计和文档定位接口问题。
func (a Specialists) Diagnose(ctx context.Context, scope mcp.Scope, query string, entities map[string]string, rateLimit bool) (Output, error) {
	evidence := mcp.Data{}
	code, endpoint, request := entities["error_code"], entities["endpoint"], entities["request_id"]
	var app string
	missingLog := false
	if request != "" {
		row, err := a.Tools.Execute(ctx, scope, "query_call_log", mcp.Data{"request_id": request})
		if err == nil && row["found"] == true {
			evidence["call_log"] = row
			// 日志只补充缺失的错误码和接口路径，保留用户已提供的线索。
			if code == "" {
				code, _ = row["error_code"].(string)
			}
			if endpoint == "" {
				endpoint, _ = row["endpoint"].(string)
			}
			app, _ = row["app_id"].(string)
		} else {
			missingLog = true
			evidence["call_log"] = mcp.Data{"found": false, "request_id": request}
		}
	}
	// 只有密钥查询依赖日志中的应用标识。按需并行查询密钥状态、调用统计和文档，
	// 前两项查询失败时仍可使用其余证据，文档查询出错则终止诊断。
	var key, stats mcp.Data
	var group sync.WaitGroup
	if app != "" && (code == "AUTH_KEY_EXPIRED" || code == "AUTH_KEY_INVALID") {
		group.Go(func() { key, _ = a.Tools.Execute(ctx, scope, "query_apikey_status", mcp.Data{"app_id": app}) })
	}
	if rateLimit || code == "RATE_LIMIT_EXCEEDED" || code == "QUOTA_EXCEEDED" || endpoint != "" {
		group.Go(func() {
			stats, _ = a.Tools.Execute(ctx, scope, "query_recent_call_stats", mcp.Data{"endpoint": optional(endpoint), "minutes": 60})
		})
	}
	doc, err := a.errorDocument(ctx, query, code)
	group.Wait()
	if err != nil {
		return Output{}, err
	}
	if key != nil {
		evidence["apikey_status"] = key
	}
	if total, _ := stats["total"].(int); total > 0 {
		evidence["recent_stats"] = stats
	}
	out, err := a.explain(ctx, "diagnose", diagnosticPrompt, query, evidence, doc)
	// 指定请求的日志缺失或查询失败时，即使模型未建议建单也要交由工单跟进。
	out.NeedTicket = out.NeedTicket || missingLog
	return out, err
}

// diagnosticPrompt 限定诊断依据、密钥展示方式和需要人工排查时的建单标记。
const diagnosticPrompt = `你是 API 平台诊断助手。基于【证据】(真实调用日志/Key状态/限流统计)和【文档】输出结构化诊断。只能依据证据与文档，不得编造；涉及密钥只展示脱敏值。
输出 JSON：{"conclusion":"一句话诊断结论", "evidence":["关键证据(含状态码/错误码/时间/脱敏Key等)"], "steps":["可执行修复步骤"], "need_ticket":true/false}。need_ticket：证据不足以定位或需人工时为 true。只输出 JSON。`
