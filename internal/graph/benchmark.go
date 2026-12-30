package graph

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"dev-support-agent/internal/model"
	"github.com/redis/go-redis/v9"
)

// questions 固定压测问题，覆盖文档、限流、计费和错误码查询。
var questions = []string{"签名算法怎么生成？", "Webhook 回调收不到怎么排查", "429 限流了怎么办", "接入 API 的流程是什么", "账单费用是怎么计算的", "SIGN_INVALID 是什么原因"}

const (
	concurrency = 4 // 同时执行请求的协程数
	repeat      = 2 // 每个问题在同一批次内的执行次数
)

// batchResult 记录单批请求的追踪标识、语义缓存命中数和延迟分位数。
type batchResult struct {
	traces []string // 按请求顺序收集的链路标识，用于分阶段统计耗时
	hits   int      // 直接复用语义缓存答复的请求数
	p95    float64  // 单次调用耗时的第 95 百分位数，单位为秒
}

// percentile 对样本副本排序，按最接近的下标取值，正好居中时选偶数下标。
func percentile(data []float64, p float64) float64 {
	if len(data) == 0 {
		return 0
	}
	ordered := slices.Clone(data)
	slices.Sort(ordered)
	k := int(math.RoundToEven(p / 100 * float64(len(data)-1)))
	return ordered[max(0, min(len(data)-1, k))]
}

// runBatch 按固定并发度执行每个问题，分别统计单次调用耗时和整批吞吐量。
func runBatch(ctx context.Context, runner model.Runner, label string, w io.Writer) (batchResult, error) {
	n := len(questions) * repeat
	latencies := make([]float64, n)
	results := make([]model.Result, n)
	errs := make([]error, n)
	jobs := make(chan int, n)
	for i := 0; i < n; i++ {
		jobs <- i
	}
	close(jobs)
	start := time.Now()
	var group sync.WaitGroup
	for worker := 0; worker < concurrency; worker++ {
		group.Go(func() {
			for i := range jobs {
				// 同批重复问题使用不同会话，避免后一次被当成追问。
				q := model.Request{TenantID: "t_acme", UserID: "u_acme_dev", ConversationID: fmt.Sprintf("bench_%s_%d", label, i), Query: questions[i/repeat]}
				t := time.Now()
				results[i], errs[i] = runner.Run(ctx, q)
				latencies[i] = time.Since(t).Seconds()
			}
		})
	}
	// 先等本批全部请求结束，再按输入顺序检查错误和汇总结果。
	group.Wait()
	wall := time.Since(start).Seconds()
	b := batchResult{p95: percentile(latencies, 95)}
	sum := 0.0
	for i, r := range results {
		if errs[i] != nil {
			return b, errs[i]
		}
		if r.FromCache {
			b.hits++
		}
		b.traces = append(b.traces, r.TraceID)
		sum += latencies[i]
	}
	fmt.Fprintf(w, "\n[%s] 请求数=%d 并发=%d 总耗时=%.2fs 吞吐=%.2f req/s 缓存命中=%d\n", label, n, concurrency, wall, float64(n)/wall, b.hits)
	fmt.Fprintf(w, "  延迟 P50=%.2fs P95=%.2fs avg=%.2fs max=%.2fs\n", percentile(latencies, 50), b.p95, sum/float64(n), slices.Max(latencies))
	return b, nil
}

// stageBreakdown 按本批追踪标识汇总各阶段的平均耗时和执行次数，按耗时降序输出。
func stageBreakdown(ctx context.Context, db *sql.DB, ids []string, w io.Writer) error {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := db.QueryContext(ctx, "SELECT agent_name,AVG(duration_ms),COUNT(*) FROM agent_trace WHERE trace_id IN ("+marks+") GROUP BY agent_name ORDER BY AVG(duration_ms) DESC", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	fmt.Fprintln(w, "  阶段平均耗时(ms):")
	for rows.Next() {
		var name string
		var avg float64
		var count int
		if err := rows.Scan(&name, &avg, &count); err != nil {
			return err
		}
		fmt.Fprintf(w, "    %-18s avg=%7.0f  count=%d\n", name, avg, count)
	}
	return rows.Err()
}

// Benchmark 先删除 t_acme 的语义缓存，再连续运行冷启动和预热两批请求，比较延迟。
// 压测会调用实际执行器，保留路由缓存和会话历史，重复运行会复用相同的会话标识。
func Benchmark(ctx context.Context, db *sql.DB, rdb *redis.Client, runner model.Runner, w io.Writer) error {
	if err := rdb.Del(ctx, "semcache:t_acme").Err(); err != nil {
		return err
	}
	cold, err := runBatch(ctx, runner, "冷启动-无缓存", w)
	if err != nil {
		return err
	}
	if err = stageBreakdown(ctx, db, cold.traces, w); err != nil {
		return err
	}
	warm, err := runBatch(ctx, runner, "缓存预热", w)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "\n==== 优化对比 ====\n  P95: 冷启动 %.2fs -> 预热 %.2fs (降低 %.0f%%)\n", cold.p95, warm.p95, (1-warm.p95/cold.p95)*100)
	return nil
}
