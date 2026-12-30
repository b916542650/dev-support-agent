package graph

import (
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"dev-support-agent/internal/model"
)

// reportRunner 用函数模拟执行器，使评估和压测逻辑可独立测试。
type reportRunner func(context.Context, model.Request) (model.Result, error)

// Run 把请求转交给测试提供的函数。
func (f reportRunner) Run(ctx context.Context, q model.Request) (model.Result, error) {
	return f(ctx, q)
}

// TestEvaluationReports 验证评估请求的身份与顺序，并用已知错误核对各指标和失败归因。
func TestEvaluationReports(t *testing.T) {
	cases, err := decodeCases[evalCase](dataset)
	if err != nil || len(cases) != 15 {
		t.Fatalf("dataset: %d %v", len(cases), err)
	}
	i := 0
	run := reportRunner(func(ctx context.Context, q model.Request) (model.Result, error) {
		c := cases[i]
		if q.Query != c.Query || q.ConversationID != fmt.Sprintf("eval_%s_%d", c.ID, i) || q.TenantID != c.Tenant || q.UserID != c.User || q.IsInternal {
			t.Fatal(q)
		}
		i++
		res := model.Result{Intent: c.Intent, NeedHuman: c.Human, NeedClarify: c.Clarify, Entities: c.Entities, Citations: []model.Citation{{Index: 1}}}
		switch c.ID {
		case "c01":
			res.Intent = ""
			res.Entities = nil
		case "c09":
			res.NeedHuman = false
		}
		return res, nil
	})
	result, err := score(context.Background(), run, cases)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]float64{"intent_accuracy": .933, "human_transfer_accuracy": .933, "entity_accuracy": .833, "clarify_accuracy": 1, "citation_rate": 1, "desensitization_accuracy": 1} {
		if result[k] != v {
			t.Errorf("%s got %v want %v", k, result[k], v)
		}
	}
	bad := result["badcases"].([]map[string]any)
	if len(bad) != 2 || bad[0]["attribution"] != "意图识别" || bad[0]["got_intent"] != nil || bad[1]["attribution"] != "转人工判定" {
		t.Error(bad)
	}
}

// TestBenchmarkBatch 验证批次并发上限、会话唯一性、命中统计及分位数取整规则。
func TestBenchmarkBatch(t *testing.T) {
	var mu sync.Mutex
	active, peak := 0, 0
	ids := map[string]bool{}
	run := reportRunner(func(ctx context.Context, q model.Request) (model.Result, error) {
		mu.Lock()
		active++
		peak = max(peak, active)
		ids[q.ConversationID] = true
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		mu.Lock()
		active--
		mu.Unlock()
		return model.Result{TraceID: q.ConversationID, FromCache: true}, nil
	})
	batch, err := runBatch(context.Background(), run, "缓存预热", io.Discard)
	if err != nil || len(batch.traces) != 12 || peak != 4 || len(ids) != 12 || !ids["bench_缓存预热_11"] || batch.hits != 12 {
		t.Fatal(err, batch, ids, peak)
	}
	if percentile([]float64{7, 3, 8, 4, 6, 5}, 50) != 5 || percentile([]float64{9, 3, 4}, 95) != 9 {
		t.Error("nearest index must use round-to-even")
	}
}
