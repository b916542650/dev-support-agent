package graph

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"dev-support-agent/internal/model"
	"github.com/redis/go-redis/v9"
)

// TestEvaluationCacheScope 验证评估只删除指定租户的语义缓存和全部路由缓存，保留会话与其他数据。
// 评估会删除共享键，测试仅在显式指定的独立空 Redis 库中运行。
func TestEvaluationCacheScope(t *testing.T) {
	url := os.Getenv("DEVSUPPORT_EMPTY_EVAL_REDIS_URL")
	if url == "" {
		t.Skip("set DEVSUPPORT_EMPTY_EVAL_REDIS_URL to a dedicated empty Redis DB")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	db := redis.NewClient(opts)
	defer db.Close()
	ctx := context.Background()
	if n, err := db.DBSize(ctx).Result(); err != nil || n != 0 {
		t.Fatalf("expected an empty database, %d keys, err=%v", n, err)
	}
	remove := []string{"semcache:t_acme", "semcache:t_globex", "semcache:t_initech"}
	for i := 0; i < 111; i++ {
		remove = append(remove, fmt.Sprintf("routecache:%d", i))
	}
	keep := []string{"semcache:t_unrelated", "mem:hist:eval_c01_0", "mem:ent:eval_c01_0", "unrelated:routecache:1"}
	keys := append(append([]string{}, keep...), remove...)
	defer db.Del(ctx, keys...)
	for _, k := range keys {
		if err := db.Set(ctx, k, "marker", time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	runner := reportRunner(func(ctx context.Context, req model.Request) (model.Result, error) {
		n++
		if n == 1 {
			if got, err := db.Exists(ctx, remove...).Result(); err != nil || got != 0 {
				t.Fatalf("expected zero stale keys before scoring, got %d (%v)", got, err)
			}
			if got, err := db.Exists(ctx, keep...).Result(); err != nil || got != int64(len(keep)) {
				t.Fatalf("unrelated data removed, %d remain (%v)", got, err)
			}
		}
		return model.Result{}, nil
	})
	if _, err := Evaluate(ctx, db, runner); err != nil || n != 15 {
		t.Fatalf("ran %d cases, err=%v", n, err)
	}
}
