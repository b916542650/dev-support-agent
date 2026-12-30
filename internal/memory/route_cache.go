package memory

import (
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dev-support-agent/internal/skill"
	"github.com/redis/go-redis/v9"
)

// routeKey 对问题去除首尾空白、转小写后计算摘要，兼容旧版首轮路由缓存。
func routeKey(query string) string {
	// MD5 只用于定位缓存条目，不参与身份认证。
	return fmt.Sprintf("routecache:%x", md5.Sum([]byte(strings.ToLower(strings.TrimSpace(query)))))
}

// Route 读取已识别的意图、实体及处理分支。未命中返回空指针，读取或解码失败则返回错误。
func (c Cache) Route(ctx context.Context, query string) (*skill.Decision, error) {
	raw, err := c.Client.Get(ctx, routeKey(query)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var route skill.Decision
	if err = json.Unmarshal(raw, &route); err != nil {
		return nil, err
	}
	return &route, nil
}

// StoreRoute 将首轮问题的路由结果保存 24 小时。已合并的会话实体由独立的键保存。
func (c Cache) StoreRoute(ctx context.Context, query string, d skill.Decision) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return c.Client.Set(ctx, routeKey(query), raw, 24*time.Hour).Err()
}
