// Package memory 负责 MySQL 业务数据、链路与用量的持久化，以及 Redis 会话记忆和缓存。
package memory

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"dev-support-agent/internal/model"
	"dev-support-agent/internal/skill"
	"github.com/redis/go-redis/v9"
)

// historyTTL 是历史消息和已提取实体各自的有效期，写入时只刷新对应键。
const historyTTL = 6 * time.Hour

// Cache 通过同一个 Redis 客户端访问会话记忆、首轮路由和租户语义缓存。
type Cache struct{ Client *redis.Client }

// History 按从旧到新的顺序读取会话中的消息。新会话没有历史时返回空列表。
func (c Cache) History(ctx context.Context, id string) ([]model.Message, error) {
	entries, err := c.Client.LRange(ctx, "mem:hist:"+id, 0, -1).Result()
	if err != nil {
		return nil, err
	}
	history := make([]model.Message, len(entries))
	for i, entry := range entries {
		if err = json.Unmarshal([]byte(entry), &history[i]); err != nil {
			return nil, err
		}
	}
	return history, nil
}

// Append 将用户问题和助手回复成对追加，只保留最近 20 条消息。
func (c Cache) Append(ctx context.Context, id, query, answer string) error {
	key := "mem:hist:" + id
	user, _ := json.Marshal(model.Message{Role: "user", Content: query})
	assistant, _ := json.Marshal(model.Message{Role: "assistant", Content: answer})
	// 追加、裁剪和续期在同一事务中执行，防止并发写入打乱一轮问答的顺序。
	_, err := c.Client.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.RPush(ctx, key, user, assistant)
		p.LTrim(ctx, key, -20, -1)
		p.Expire(ctx, key, historyTTL)
		return nil
	})
	return err
}

// Merge 把本轮非空实体合并到会话记忆，追问时可以沿用上轮的请求编号或接口名。
// WATCH 检测并发修改。发生冲突后重新读取并合并，最多尝试 8 次。
func (c Cache) Merge(ctx context.Context, id string, updates skill.Entities) (skill.Entities, error) {
	key := "mem:ent:" + id
	var merged skill.Entities
	for attempt := 0; attempt < 8; attempt++ {
		err := c.Client.Watch(ctx, func(tx *redis.Tx) error {
			raw, err := tx.Get(ctx, key).Bytes()
			if err != nil && !errors.Is(err, redis.Nil) {
				return err
			}
			// 每次尝试都从最新快照开始，避免把冲突前的旧值重新写回。
			merged = skill.Entities{}
			if len(raw) > 0 {
				if err = json.Unmarshal(raw, &merged); err != nil {
					return err
				}
			}
			for k, v := range updates {
				if v != "" {
					merged[k] = v
				}
			}
			b, err := json.Marshal(merged)
			if err != nil {
				return err
			}
			_, err = tx.TxPipelined(ctx, func(p redis.Pipeliner) error {
				p.Set(ctx, key, b, historyTTL)
				return nil
			})
			return err
		}, key)
		if !errors.Is(err, redis.TxFailedErr) {
			return merged, err
		}
	}
	return nil, redis.TxFailedErr
}
