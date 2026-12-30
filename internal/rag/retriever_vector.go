package rag

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"dev-support-agent/internal/model"
	"dev-support-agent/internal/rag/rerank"

	"github.com/milvus-io/milvus-sdk-go/v2/client"
	"github.com/milvus-io/milvus-sdk-go/v2/entity"
)

// corpus 首次检索时加载集合并构建只读的 BM25 索引。
// 加锁避免并发重复构建，空集合或加载失败时留待后续请求重试。
func (s *Store) corpus(ctx context.Context) (client.Client, *bm25, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.index != nil {
		return s.client, s.index, nil
	}
	if err := s.connect(ctx); err != nil {
		return nil, nil, err
	}
	if err := s.validate(ctx); err != nil {
		return nil, nil, err
	}
	name := s.cfg.MilvusCollection
	if err := s.client.LoadCollection(ctx, name, false); err != nil {
		return nil, nil, err
	}
	// 本地关键词索引最多读取 2000 个片段，向量检索仍在集合中执行。
	columns, err := s.client.Query(ctx, name, nil, "pk >= 0", textFieldNames(), client.WithLimit(2000))
	if err != nil {
		return nil, nil, err
	}
	var rows []*Chunk
	if err := columns.Unmarshal(&rows); err != nil {
		return nil, nil, err
	}
	if len(rows) == 0 {
		return s.client, &bm25{}, nil
	}
	s.index, err = buildBM25(rows)
	return s.client, s.index, err
}

// vectorSearch 按余弦相似度检索并返回最高分，仅在错误码过滤无结果时去掉过滤条件重试一次。
func (s *Store) vectorSearch(ctx context.Context, db client.Client, v []float32, code string) ([]*Chunk, float64, error) {
	param, err := entity.NewIndexHNSWSearchParam(64)
	if err != nil {
		return nil, 0, err
	}
	expr := ""
	if code != "" {
		expr = "error_code == " + strconv.Quote(code)
	}
	for {
		results, err := db.Search(ctx, s.cfg.MilvusCollection, nil, expr, textFieldNames(), []entity.Vector{entity.FloatVector(v)}, "embedding", entity.COSINE, recallLimit, param)
		if err != nil {
			return nil, 0, err
		}
		// Milvus SDK 2.4.2 解码空 VARCHAR 列时可能误报错误。
		// 上方已处理请求错误，只有实际返回记录时才检查结果解码错误。
		if len(results) > 0 && results[0].ResultCount > 0 {
			if results[0].Err != nil {
				return nil, 0, results[0].Err
			}
			var hits []*Chunk
			if err := results[0].Fields.Unmarshal(&hits); err != nil {
				return nil, 0, err
			}
			if len(hits) != results[0].ResultCount || len(hits) != len(results[0].Scores) {
				return nil, 0, fmt.Errorf("Milvus returned %d hits and %d scores", len(hits), len(results[0].Scores))
			}
			return hits, float64(slices.Max(results[0].Scores)), nil
		}
		if expr == "" {
			return nil, 0, nil
		}
		expr = ""
	}
}

// Search 融合向量和关键词候选，重排后按命中阈值和正文长度生成引用。
func (s *Store) Search(ctx context.Context, query, errorCode string) (model.SearchResult, error) {
	db, index, err := s.corpus(ctx)
	if err != nil {
		return model.SearchResult{}, err
	}
	vectors, err := s.vectors(ctx, []string{query})
	if err != nil {
		return model.SearchResult{}, err
	}
	hits, topVec, err := s.vectorSearch(ctx, db, vectors[0], errorCode)
	if err != nil {
		return model.SearchResult{}, err
	}
	// 错误码只约束向量检索，关键词仍在整个本地索引中匹配。
	candidates := fuse(hits, index.search(query))
	ranks, err := rerank.Rank(ctx, s.cfg, query, contents(candidates))
	if err != nil {
		return model.SearchResult{}, err
	}
	return result(s.cfg, candidates, topVec, ranks), nil
}
