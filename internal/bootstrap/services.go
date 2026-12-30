package bootstrap

import (
	"context"
	"database/sql"
	"errors"

	"dev-support-agent/internal/config"
	"dev-support-agent/internal/graph"
	"dev-support-agent/internal/model"
	"dev-support-agent/internal/rag"

	"github.com/redis/go-redis/v9"
)

// Services 包含 Web、评估和压测共用的依赖，仅在回调期间有效。
type Services struct {
	DB     *sql.DB
	Redis  *redis.Client
	Runner model.Runner
	Chat   model.ChatFunc
}

// WithServices 组装服务依赖，回调返回后按创建顺序的逆序释放资源。
func WithServices(ctx context.Context, cfg *config.Config, run func(Services) error) error {
	db, err := OpenDB(cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	chat, embed, err := config.Models(ctx, cfg)
	if err != nil {
		return err
	}
	store := rag.New(cfg, embed)
	defer store.Close()
	options, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return errors.New("invalid REDIS_URL")
	}
	rdb := redis.NewClient(options)
	defer rdb.Close()
	// 在线对话、评估和压测共用编排器及其存储，评估产生的工单和用量也会保留。
	runner := graph.New(db, rdb, cfg, chat, embed, store.Search)
	return run(Services{DB: db, Redis: rdb, Runner: runner, Chat: chat})
}
