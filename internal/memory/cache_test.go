package memory

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"dev-support-agent/internal/model"
	"dev-support-agent/internal/skill"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// TestRouteKey 用已知摘要核对缓存键前缀和问题规范化顺序。
func TestRouteKey(t *testing.T) {
	if key := routeKey("  HeLlO "); key != "routecache:5d41402abc4b2a76b9719d911017c592" {
		t.Error(key)
	}
}

// TestRedisCompatibility 在隔离的 Redis 中验证旧数据解码、消息窗口、有效期和跨租户隔离。
func TestRedisCompatibility(t *testing.T) {
	url := os.Getenv("DEVSUPPORT_TEST_REDIS_URL")
	if url == "" {
		t.Skip("set DEVSUPPORT_TEST_REDIS_URL to an isolated test Redis")
	}
	opt, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	r := redis.NewClient(opt)
	defer r.Close()
	ctx := context.Background()
	id := "test_" + uuid.NewString()
	defer r.Del(ctx, "mem:hist:"+id, "mem:ent:"+id, "semcache:"+id, routeKey(id))
	cache := Cache{Client: r}
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	// 旧数据中的状态码可以是数字，本轮空字段也不能清除已知请求编号。
	check(r.Set(ctx, "mem:ent:"+id, `{"http_status":401,"request_id":"req_kept"}`, time.Hour).Err())
	got, err := cache.Merge(ctx, id, skill.Entities{"request_id": "", "endpoint": "/v1"})
	check(err)
	if got["request_id"] != "req_kept" || got["http_status"] != "401" || got["endpoint"] != "/v1" {
		t.Fatal(got)
	}
	// 写入 11 轮共 22 条消息，检查最早的一轮是否成对移出窗口。
	for i := 0; i < 11; i++ {
		check(cache.Append(ctx, id, strings.Repeat("一", i), "answer"))
	}
	history, err := cache.History(ctx, id)
	check(err)
	if len(history) != 20 || history[0].Content != "一" || history[19].Role != "assistant" {
		t.Fatal(history)
	}
	check(cache.StoreRoute(ctx, id, skill.Decision{Intent: "billing", Entities: skill.Entities{"month": "2026-06"}, Route: []string{"billing", "doc_rag"}}))
	d, err := cache.Route(ctx, " "+strings.ToUpper(id))
	check(err)
	if d == nil || d.Entities["month"] != "2026-06" || len(d.Route) != 2 {
		t.Fatal(d)
	}
	for key, ttl := range map[string]time.Duration{"mem:ent:" + id: 6 * time.Hour, "mem:hist:" + id: 6 * time.Hour, routeKey(id): 24 * time.Hour} {
		if got := r.TTL(ctx, key).Val(); got > ttl || got < ttl-time.Minute {
			t.Errorf("%s ttl %s", key, got)
		}
	}
	check(r.LPush(ctx, "semcache:"+id, `{"embedding":[1,0],"answer":"缓存","citations":[],"card":{"steps":[]}}`).Err())
	v := []float32{1, 0}
	for _, tc := range []struct {
		id  string
		v   []float32
		hit bool
	}{{id, v, true}, {id + "other", v, false}, {id, []float32{0, 1}, false}} {
		got, err := cache.Lookup(ctx, tc.id, tc.v, .95)
		check(err)
		if (got != nil) != tc.hit || (got != nil && got.Answer != "缓存") {
			t.Fatal(tc, got)
		}
	}
	// 超过容量后，旧答复应被淘汰，等分时优先命中最新记录。
	for i := 0; i < 201; i++ {
		check(cache.StoreAnswer(ctx, id, "问题", v, model.Result{Answer: "答案", Intent: "doc_qa"}))
	}
	if n := r.LLen(ctx, "semcache:"+id).Val(); n != 200 {
		t.Fatal(n)
	}
	if got, e := cache.Lookup(ctx, id, v, .95); e != nil || got == nil || got.Answer != "答案" {
		t.Fatal(got, e)
	}
}
