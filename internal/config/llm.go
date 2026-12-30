package config

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"dev-support-agent/internal/model"
	emb "github.com/cloudwego/eino-ext/components/embedding/openai"
	llm "github.com/cloudwego/eino-ext/components/model/openai"
	emodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// modelFor 将意图识别、澄清和闲聊等任务交给小模型，诊断、生成及未知任务默认使用大模型。
func (c *Config) modelFor(task string) string {
	switch task {
	case "intent", "clarify", "chitchat", "route", "cache_match":
		return c.SmallModel
	default:
		return c.LargeModel
	}
}

// Models 创建共用 HTTP 客户端的 Eino 对话和向量化函数。
// 密钥延迟到实际调用时校验，便于未配置模型的环境使用登录、健康检查和离线维护功能。
func Models(ctx context.Context, c *Config) (model.ChatFunc, model.EmbedFunc, error) {
	client := &http.Client{Transport: retryTransport{http.DefaultTransport}, Timeout: 10 * time.Minute}
	chat, err := llm.NewChatModel(ctx, &llm.ChatModelConfig{APIKey: c.APIKey, BaseURL: c.BaseURL, Model: c.LargeModel, HTTPClient: client})
	if err != nil {
		return nil, nil, err
	}
	encoding := emb.EmbeddingEncodingFormatFloat
	embed, err := emb.NewEmbedder(ctx, &emb.EmbeddingConfig{APIKey: c.APIKey, BaseURL: c.BaseURL, Model: c.EmbeddingModel, Dimensions: &c.EmbeddingDim, EncodingFormat: &encoding, HTTPClient: client})
	if err != nil {
		return nil, nil, err
	}
	noKey := errors.New("DASHSCOPE_API_KEY 未配置，无法调用 LLM")
	// 每次调用按任务选择模型和温度，复用客户端时不修改其他请求的参数。
	generate := func(ctx context.Context, task string, msgs []model.Message, temperature float64) (string, int, error) {
		if c.APIKey == "" {
			return "", 0, noKey
		}
		input := make([]*schema.Message, len(msgs))
		for i, m := range msgs {
			input[i] = &schema.Message{Role: schema.RoleType(m.Role), Content: m.Content}
		}
		out, err := chat.Generate(ctx, input, emodel.WithModel(c.modelFor(task)), emodel.WithTemperature(float32(temperature)))
		if err != nil {
			return "", 0, err
		}
		// 部分兼容服务不返回用量，此时保留回复并按零计入链路统计。
		tokens := 0
		if out.ResponseMeta != nil && out.ResponseMeta.Usage != nil {
			tokens = out.ResponseMeta.Usage.TotalTokens
		}
		return out.Content, tokens, nil
	}
	// 批量结果与输入文本按下标对应，数量或维度不符时整批拒绝，避免切片关联错误。
	vectorize := func(ctx context.Context, texts []string) ([][]float32, error) {
		if c.APIKey == "" {
			return nil, noKey
		}
		v, err := embed.EmbedStrings(ctx, texts)
		if err != nil {
			return nil, err
		}
		if len(v) != len(texts) {
			return nil, fmt.Errorf("expected %d embeddings, got %d", len(texts), len(v))
		}
		// Milvus 的浮点向量列使用 float32，统一在模型适配层转换精度。
		vectors := make([][]float32, len(v))
		for i, row := range v {
			if len(row) != c.EmbeddingDim {
				return nil, fmt.Errorf("embedding %d has %d dimensions, expected %d", i, len(row), c.EmbeddingDim)
			}
			vectors[i] = make([]float32, len(row))
			for j, x := range row {
				vectors[i][j] = float32(x)
			}
		}
		return vectors, nil
	}
	return generate, vectorize, nil
}

// retryTransport 为对话和向量化请求提供同一套退避重试策略。
type retryTransport struct{ base http.RoundTripper }

// RoundTrip 仅对传输失败、HTTP 429 和服务端错误重试，含首次请求最多发送三次。
// 上下文已取消或请求体无法重新读取时，直接返回本次结果。
func (t retryTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r
	for attempt := 0; ; attempt++ {
		resp, err := t.base.RoundTrip(req)
		if attempt >= 2 || r.GetBody == nil || r.Context().Err() != nil || (err == nil && resp.StatusCode != 429 && resp.StatusCode < 500) {
			return resp, err
		}
		if resp != nil {
			resp.Body.Close()
		}
		// 两次等待分别为 500 毫秒和 1 秒，取消请求可立即中止等待。
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After((500 * time.Millisecond) << attempt):
		}
		// 复制请求并重新打开请求体，避免把上一次已经读完的内容发给模型。
		req = r.Clone(r.Context())
		req.Body, err = r.GetBody()
		if err != nil {
			return nil, err
		}
	}
}
