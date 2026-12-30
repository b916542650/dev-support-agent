// Package rerank 通过 DashScope 原生接口对检索候选进行重排。
package rerank

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"dev-support-agent/internal/config"
)

// Result 记录候选正文的位置和模型给出的相关性分数。
type Result struct {
	Index int     `json:"index"`           // 在输入文档列表中从零开始的下标
	Score float64 `json:"relevance_score"` // 未经舍入的相关性分数
}

// httpClient 复用 HTTP 连接，单次重排请求最多等待 30 秒。
var httpClient = &http.Client{Timeout: 30 * time.Second}

// Rank 按服务返回的顺序保留最多五项结果，只有一个候选时仍请求评分以判断是否命中。
func Rank(ctx context.Context, cfg *config.Config, query string, documents []string) ([]Result, error) {
	const topN = 5
	if len(documents) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(map[string]any{
		"model":      cfg.RerankModel,
		"input":      map[string]any{"query": query, "documents": documents},
		"parameters": map[string]any{"return_documents": false, "top_n": topN},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.RerankURL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// 与 Python SDK 保持一致，非 200 响应视为没有重排结果。
	if resp.StatusCode != http.StatusOK {
		return nil, nil
	}
	var response struct {
		Output struct {
			Results []Result `json:"results"`
		} `json:"output"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, err
	}
	results := response.Output.Results
	results = results[:min(len(results), topN)]
	// 下游用此下标回查原文，越界时拒绝整批结果。
	for _, r := range results {
		if r.Index < 0 || r.Index >= len(documents) {
			return nil, fmt.Errorf("rerank: invalid result index %d", r.Index)
		}
	}
	return results, nil
}
