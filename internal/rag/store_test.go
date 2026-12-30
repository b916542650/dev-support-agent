package rag

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"dev-support-agent/internal/config"

	"github.com/milvus-io/milvus-sdk-go/v2/client"
	"github.com/milvus-io/milvus-sdk-go/v2/entity"
)

// legacyCollection 模拟已有集合的只读操作，意外写入会调用空的内嵌客户端并使测试失败。
type legacyCollection struct {
	client.Client
	schema      *entity.Schema
	expressions []string
}

// HasCollection 模拟目标集合已存在。
func (c *legacyCollection) HasCollection(context.Context, string) (bool, error) { return true, nil }

// DescribeCollection 返回测试指定的集合结构，供兼容性检查使用。
func (c *legacyCollection) DescribeCollection(context.Context, string) (*entity.Collection, error) {
	return &entity.Collection{Schema: c.schema}, nil
}

// DescribeIndex 提供符合既有配置的 HNSW 余弦索引。
func (c *legacyCollection) DescribeIndex(context.Context, string, string, ...client.IndexOption) ([]entity.Index, error) {
	idx, err := entity.NewIndexHNSW(entity.COSINE, 16, 200)
	return []entity.Index{idx}, err
}

// LoadCollection 模拟已有集合成功加载。
func (c *legacyCollection) LoadCollection(context.Context, string, bool, ...client.LoadCollectionOption) error {
	return nil
}

// legacyRow 构造同时包含主键、正文和引用字段的旧版记录。
func legacyRow() client.ResultSet {
	return client.ResultSet{
		entity.NewColumnInt64("pk", []int64{144}),
		entity.NewColumnVarChar("content", []string{"回调签名"}),
		entity.NewColumnVarChar("doc_title", []string{"鉴权"}),
		entity.NewColumnVarChar("section", []string{"验签"}),
		entity.NewColumnVarChar("category", []string{"回调"}),
		entity.NewColumnVarChar("error_code", []string{""}),
		entity.NewColumnVarChar("version", []string{"v2"}),
	}
}

// Query 校验语料加载使用的主键条件并返回旧版记录。
func (c *legacyCollection) Query(_ context.Context, _ string, _ []string, expr string, _ []string, _ ...client.SearchQueryOptionFunc) (client.ResultSet, error) {
	if expr != "pk >= 0" {
		return nil, fmt.Errorf("unexpected query: %s", expr)
	}
	return legacyRow(), nil
}

// Search 记录过滤条件，模拟带过滤条件时空结果伴随解码错误的情形。
func (c *legacyCollection) Search(_ context.Context, name string, _ []string, expr string, _ []string, vec []entity.Vector, field string, metric entity.MetricType, limit int, _ entity.SearchParam, _ ...client.SearchQueryOptionFunc) ([]client.SearchResult, error) {
	c.expressions = append(c.expressions, expr)
	if name != "knowledge_chunk" || len(vec) != 1 || field != "embedding" || metric != entity.COSINE || limit != 20 {
		return nil, fmt.Errorf("wrong vector search parameters")
	}
	if expr != "" {
		return []client.SearchResult{{ResultCount: 0, Err: fmt.Errorf("FieldData type not matched")}}, nil
	}
	return []client.SearchResult{{Fields: legacyRow(), Scores: []float32{.8}, ResultCount: 1}}, nil
}

// TestReadLegacyCollectionAndRetryMissingErrorCode 验证读取旧集合时会取消未命中的错误码过滤并保留原文版本。
func TestReadLegacyCollectionAndRetryMissingErrorCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"output":{"results":[{"index":0,"relevance_score":0.11256}]}}`)
	}))
	defer srv.Close()
	cfg := &config.Config{MilvusCollection: "knowledge_chunk", EmbeddingDim: 2, RerankURL: srv.URL, RAGVecHitThreshold: .45, RAGScoreThreshold: .3}
	store := New(cfg, func(context.Context, []string) ([][]float32, error) { return [][]float32{{.1, .2}}, nil })
	db := &legacyCollection{schema: collectionSchema(cfg)}
	store.client = db
	got, err := store.Search(t.Context(), "验签", "SIGN_INVALID")
	if err != nil || !got.Hit || got.Context != "[1] 《鉴权》- 验签\n回调签名" || len(got.Citations) != 1 || got.Citations[0].Version != "v2" || got.Citations[0].Score != .113 || !slices.Equal(db.expressions, []string{`error_code == "SIGN_INVALID"`, ""}) {
		t.Fatalf("got=%+v err=%v expr=%v", got, err, db.expressions)
	}
}

// TestRejectIncompatibleCollectionWithoutRebuilding 验证主键生成方式或向量维度不兼容时返回错误并保留原集合。
func TestRejectIncompatibleCollectionWithoutRebuilding(t *testing.T) {
	cfg := &config.Config{MilvusCollection: "knowledge_chunk", EmbeddingDim: 1024}
	store := New(cfg, nil)
	schema := collectionSchema(cfg)
	db := &legacyCollection{schema: schema}
	store.client = db
	if err := store.Ensure(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	schema.PKField().AutoID = false
	if err := store.Ensure(t.Context(), false); err == nil {
		t.Fatal("accepted non-auto pk")
	}
	schema.PKField().AutoID = true
	cfg.EmbeddingDim = 1536
	if err := store.Ensure(t.Context(), false); err == nil {
		t.Fatal("accepted wrong dimension")
	}
}

// writeCollection 记录新建集合的结构、索引和最近一批写入列。
type writeCollection struct {
	client.Client
	schema *entity.Schema
	index  entity.Index
	fields client.ResultSet
}

// HasCollection 模拟首次导入时集合尚不存在。
func (w *writeCollection) HasCollection(context.Context, string) (bool, error) { return false, nil }

// CreateCollection 记录重建使用的集合结构。
func (w *writeCollection) CreateCollection(_ context.Context, s *entity.Schema, _ int32, _ ...client.CreateCollectionOption) error {
	w.schema = s
	return nil
}

// CreateIndex 检查索引目标列并保存索引参数。
func (w *writeCollection) CreateIndex(_ context.Context, _, field string, idx entity.Index, _ bool, _ ...client.IndexOption) error {
	if field != "embedding" {
		return fmt.Errorf("unexpected index field %s", field)
	}
	w.index = idx
	return nil
}

// LoadCollection 模拟新集合成功加载。
func (w *writeCollection) LoadCollection(context.Context, string, bool, ...client.LoadCollectionOption) error {
	return nil
}

// Insert 保存写入列并按行数模拟返回整型主键。
func (w *writeCollection) Insert(_ context.Context, _, _ string, cols ...entity.Column) (entity.Column, error) {
	w.fields = cols
	return entity.NewColumnInt64("pk", make([]int64, w.fields.Len())), nil
}

// Flush 模拟写入数据已成功刷盘。
func (w *writeCollection) Flush(context.Context, string, bool, ...client.FlushOption) error {
	return nil
}

// TestRebuildUsesLegacySchemaAndEmbeddingBatchSizes 验证重建沿用既有字段和索引定义，每批至多生成 10 条向量。
func TestRebuildUsesLegacySchemaAndEmbeddingBatchSizes(t *testing.T) {
	var batches []int
	store := New(&config.Config{MilvusCollection: "knowledge_chunk", EmbeddingDim: 2}, func(ctx context.Context, texts []string) ([][]float32, error) {
		batches = append(batches, len(texts))
		out := make([][]float32, len(texts))
		for i := range out {
			out[i] = []float32{1, 2}
		}
		return out, nil
	})
	w := &writeCollection{}
	store.client = w
	rows := make([]*Chunk, 11)
	for i := range rows {
		rows[i] = &Chunk{Content: fmt.Sprint(i), ErrorCode: "SIGN_INVALID", Version: "v1"}
	}
	if err := store.Rebuild(t.Context(), [][]*Chunk{rows}); err != nil {
		t.Fatal(err)
	}
	pk := w.schema.PKField()
	if pk == nil || !pk.AutoID || pk.DataType != entity.FieldTypeInt64 || pk.Name != "pk" || w.schema.EnableDynamicField || w.index.IndexType() != entity.HNSW || w.index.Params()["metric_type"] != "COSINE" {
		t.Fatalf("incompatible schema or index: %v %v", w.schema, w.index)
	}
	if !slices.Equal(batches, []int{10, 1}) || w.fields.GetColumn("pk") != nil || w.fields.Len() != 11 || w.fields.GetColumn("embedding").Type() != entity.FieldTypeFloatVector {
		t.Fatalf("invalid insert %v batches %v", w.fields, batches)
	}
	var read []*Chunk
	if err := w.fields.Unmarshal(&read); err != nil || len(read) != 11 || *read[10] != *rows[10] {
		t.Fatalf("inconsistent chunks: %+v %v", read, err)
	}
}

// TestRebuildRejectsOversizeMilvusFieldsBeforeEmbedding 验证任一片段的文本列超过字节上限时，在调用向量模型前终止导入。
func TestRebuildRejectsOversizeMilvusFieldsBeforeEmbedding(t *testing.T) {
	store := New(&config.Config{}, nil)
	for _, tc := range []struct {
		field string
		row   Chunk
	}{
		{"content", Chunk{Content: strings.Repeat("字", 1334)}},
		{"doc_title", Chunk{DocTitle: strings.Repeat("字", 86)}},
		{"section", Chunk{Section: strings.Repeat("字", 86)}},
		{"category", Chunk{Category: strings.Repeat("字", 22)}},
		{"error_code", Chunk{ErrorCode: strings.Repeat("A", 65)}},
		{"version", Chunk{Version: strings.Repeat("v", 33)}},
	} {
		err := store.Rebuild(t.Context(), [][]*Chunk{{{Content: "valid"}}, {&tc.row}})
		if err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("expected %s rejection before embedding: %v", tc.field, err)
		}
	}
}
