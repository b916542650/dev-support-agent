package memory

import (
	"context"
	"encoding/json"
	"math"

	"dev-support-agent/internal/model"
	"github.com/redis/go-redis/v9"
)

// CachedAnswer 保存可直接复用的文档答复。Redis 中每条记录都带有原问题的向量。
type CachedAnswer struct {
	Query      string           `json:"query"`     // 产生这条答复的原始问题
	Embedding  []float32        `json:"embedding"` // 用于和新问题计算余弦相似度的向量
	Answer     string           `json:"answer"`    // 可直接返回的答复正文
	Citations  []model.Citation `json:"citations"` // 随答复一起复用的引用
	Card       map[string]any   `json:"card"`      // 与正文对应的结构化卡片
	Intent     string           `json:"intent"`    // 生成答复时识别的意图
	Similarity float64          `json:"-"`         // 本次查询的相似度，只用于链路展示，不写入缓存
}

// cosine 计算等长向量的余弦相似度，使用双精度累加，并在分母中加入极小值以兼容零向量。
func cosine(a, b []float32) float64 {
	var ab, aa, bb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		ab += x * y
		aa += x * x
		bb += y * y
	}
	return ab / (math.Sqrt(aa)*math.Sqrt(bb) + 1e-9)
}

// Lookup 在当前租户的答复中查找相似度最高的一条。低于阈值时返回未命中。
func (c Cache) Lookup(ctx context.Context, tenant string, v []float32, threshold float64) (*CachedAnswer, error) {
	entries, err := c.Client.LRange(ctx, "semcache:"+tenant, 0, -1).Result()
	if err != nil {
		return nil, err
	}
	var best *CachedAnswer
	score := -1.
	for _, raw := range entries {
		var e CachedAnswer
		if err = json.Unmarshal([]byte(raw), &e); err != nil {
			return nil, err
		}
		// 切换向量维度后旧条目仍可能存在，维度不符的向量不能直接比较。
		if len(v) != len(e.Embedding) {
			continue
		}
		// 列表从最新记录开始，分数相同时保留先遇到的答复。
		if sim := cosine(v, e.Embedding); sim > score {
			best, score = &e, sim
		}
	}
	if best == nil || score < threshold {
		return nil, nil
	}
	// 命中判定用原始分数，展示时才保留四位小数。
	best.Similarity = math.RoundToEven(score*1e4) / 1e4
	if best.Citations == nil {
		best.Citations = []model.Citation{}
	}
	return best, nil
}

// StoreAnswer 将首轮文档问答放到列表头部，每个租户最多保留最近写入的 200 条。
// 读取命中不会改变列表顺序，向量直接复用本轮查询结果。
func (c Cache) StoreAnswer(ctx context.Context, tenant, query string, v []float32, r model.Result) error {
	raw, err := json.Marshal(CachedAnswer{Query: query, Embedding: v, Answer: r.Answer, Citations: r.Citations, Card: r.Card, Intent: r.Intent})
	if err != nil {
		return err
	}
	key := "semcache:" + tenant
	_, err = c.Client.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.LPush(ctx, key, raw)
		p.LTrim(ctx, key, 0, 199)
		return nil
	})
	return err
}
