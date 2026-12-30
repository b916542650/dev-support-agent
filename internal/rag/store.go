package rag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"dev-support-agent/internal/config"
	"dev-support-agent/internal/model"

	"github.com/milvus-io/milvus-sdk-go/v2/client"
	"github.com/milvus-io/milvus-sdk-go/v2/entity"
)

// Store 管理 Milvus 连接、向量生成和本地关键词索引。
type Store struct {
	cfg    *config.Config  // 提供连接地址、集合名称和向量维度
	embed  model.EmbedFunc // 将文档片段或查询文本批量转换为向量
	mu     sync.Mutex      // 保护连接和索引的初始化、替换与清理
	client client.Client   // 按需建立并复用的 Milvus 连接
	index  *bm25           // 从当前集合读取的只读关键词索引
}

// New 保存检索配置和向量生成函数，首次使用时才连接 Milvus。
func New(cfg *config.Config, embed model.EmbedFunc) *Store {
	return &Store{cfg: cfg, embed: embed}
}

// Close 关闭当前连接并清除关联索引，重复调用不会重复关闭。
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client == nil {
		return nil
	}
	err := s.client.Close()
	s.client = nil
	s.index = nil
	return err
}

// connect 要求调用方持锁，优先复用连接，新建连接时单次最多等待 10 秒，失败后可重试。
func (s *Store) connect(ctx context.Context) error {
	if s.client != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	db, err := client.NewClient(ctx, client.Config{Address: s.cfg.MilvusAddr})
	if err != nil {
		return err
	}
	s.client = db
	return nil
}

// textColumns 统一定义创建集合、导入前校验和按列写入所用的文本字段。
var textColumns = []struct {
	name     string
	maxBytes int // Milvus 文本列的字节上限
	value    func(*Chunk) string
}{
	{"content", 4000, func(c *Chunk) string { return c.Content }},
	{"doc_title", 256, func(c *Chunk) string { return c.DocTitle }},
	{"section", 256, func(c *Chunk) string { return c.Section }},
	{"category", 64, func(c *Chunk) string { return c.Category }},
	{"error_code", 64, func(c *Chunk) string { return c.ErrorCode }},
	{"version", 32, func(c *Chunk) string { return c.Version }},
}

// textFieldNames 按列定义顺序返回检索时需要读取的文本字段名。
func textFieldNames() []string {
	names := make([]string, len(textColumns))
	for i, col := range textColumns {
		names[i] = col.name
	}
	return names
}

// collectionSchema 定义自增主键、指定维度的向量列和有长度限制的文本列。
func collectionSchema(cfg *config.Config) *entity.Schema {
	schema := entity.NewSchema().WithName(cfg.MilvusCollection).WithAutoID(true).
		WithField(entity.NewField().WithName("pk").WithDataType(entity.FieldTypeInt64).WithIsPrimaryKey(true).WithIsAutoID(true)).
		WithField(entity.NewField().WithName("embedding").WithDataType(entity.FieldTypeFloatVector).WithDim(int64(cfg.EmbeddingDim)))
	for _, col := range textColumns {
		schema.WithField(entity.NewField().WithName(col.name).WithDataType(entity.FieldTypeVarChar).WithMaxLength(int64(col.maxBytes)))
	}
	return schema
}

// validate 检查必需字段的类型、主键设置、向量维度及余弦相似度 HNSW 索引。
func (s *Store) validate(ctx context.Context) error {
	name := s.cfg.MilvusCollection
	collection, err := s.client.DescribeCollection(ctx, name)
	if err != nil {
		return err
	}
	actual := map[string]*entity.Field{}
	for _, f := range collection.Schema.Fields {
		actual[f.Name] = f
	}
	for _, want := range collectionSchema(s.cfg).Fields {
		f := actual[want.Name]
		if f == nil || f.DataType != want.DataType || f.PrimaryKey != want.PrimaryKey || f.AutoID != want.AutoID || f.TypeParams[entity.TypeParamDim] != want.TypeParams[entity.TypeParamDim] {
			return fmt.Errorf("Milvus %s: incompatible field %s (expected %s, params %v, primary=%t, autoID=%t)", name, want.Name, want.DataType, want.TypeParams, want.PrimaryKey, want.AutoID)
		}
	}
	indexes, err := s.client.DescribeIndex(ctx, name, "embedding")
	if err != nil {
		return err
	}
	for _, idx := range indexes {
		if idx.IndexType() == entity.HNSW && idx.Params()["metric_type"] == "COSINE" {
			return nil
		}
	}
	return fmt.Errorf("Milvus %s: expected a COSINE HNSW index on embedding", name)
}

// Ensure 供显式初始化命令检查或创建集合，指定重建时会删除原集合。
// 检索路径只校验已有集合，不自动创建集合或修复结构。
func (s *Store) Ensure(ctx context.Context, recreate bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensure(ctx, recreate)
}

// ensure 在持锁期间检查集合，创建或重建时同步建立并加载向量索引。
func (s *Store) ensure(ctx context.Context, recreate bool) error {
	if err := s.connect(ctx); err != nil {
		return err
	}
	name := s.cfg.MilvusCollection
	exists, err := s.client.HasCollection(ctx, name)
	if err != nil {
		return err
	}
	if exists && !recreate {
		return s.validate(ctx)
	}
	s.index = nil
	if exists {
		if err := s.client.DropCollection(ctx, name); err != nil {
			return err
		}
	}
	idx, err := entity.NewIndexHNSW(entity.COSINE, 16, 200)
	if err != nil {
		return err
	}
	if err := s.client.CreateCollection(ctx, collectionSchema(s.cfg), 1); err != nil {
		return err
	}
	if err := s.client.CreateIndex(ctx, name, "embedding", idx, false); err != nil {
		return err
	}
	return s.client.LoadCollection(ctx, name, false)
}

// vectors 批量生成向量并核对数量和维度，避免正文与向量错位或维度不兼容。
func (s *Store) vectors(ctx context.Context, texts []string) ([][]float32, error) {
	if s.embed == nil {
		return nil, errors.New("embedding model is not configured")
	}
	vectors, err := s.embed(ctx, texts)
	if err != nil {
		return nil, err
	}
	if len(vectors) != len(texts) {
		return nil, fmt.Errorf("embedding returned %d vectors for %d texts", len(vectors), len(texts))
	}
	for _, v := range vectors {
		if len(v) != s.cfg.EmbeddingDim {
			return nil, fmt.Errorf("embedding dimension %d, expected %d", len(v), s.cfg.EmbeddingDim)
		}
	}
	return vectors, nil
}

// contents 按原顺序提取正文，确保返回的下标仍对应原片段。
func contents(rows []*Chunk) []string {
	texts := make([]string, len(rows))
	for i, row := range rows {
		texts[i] = row.Content
	}
	return texts
}

// Rebuild 按文档分组预检片段并生成全部向量，成功后才替换集合。
// 重建过程没有跨批次事务，删除旧集合后的写入失败无法自动回滚。
func (s *Store) Rebuild(ctx context.Context, groups [][]*Chunk) error {
	// Milvus 的 VARCHAR 上限以 UTF-8 字节计，中文字符可能占多个字节。
	var rows []*Chunk
	for _, group := range groups {
		for _, row := range group {
			for _, col := range textColumns {
				if n := len(col.value(row)); n > col.maxBytes {
					return fmt.Errorf("Milvus chunk %d: %s has %d UTF-8 bytes, maximum %d", len(rows)+1, col.name, n, col.maxBytes)
				}
			}
			rows = append(rows, row)
		}
	}
	var vectors [][]float32
	for _, group := range groups {
		// 同一文档每批最多生成 10 条向量，不跨文档合并。
		for batch := range slices.Chunk(contents(group), 10) {
			v, err := s.vectors(ctx, batch)
			if err != nil {
				return err
			}
			vectors = append(vectors, v...)
		}
	}
	if len(rows) == 0 {
		return errors.New("refusing to replace Milvus collection with empty knowledge base")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensure(ctx, true); err != nil {
		return err
	}
	// 每批写入 256 行以内，向量与正文从同一位置开始截取。
	for batch := range slices.Chunk(rows, 256) {
		if err := s.insert(ctx, batch, vectors[:len(batch)]); err != nil {
			return err
		}
		vectors = vectors[len(batch):]
	}
	return s.client.Flush(ctx, s.cfg.MilvusCollection, false)
}

// insert 按相同顺序组装向量列和文本列，核对 Milvus 返回的主键类型与数量。
func (s *Store) insert(ctx context.Context, rows []*Chunk, vectors [][]float32) error {
	cols := []entity.Column{entity.NewColumnFloatVector("embedding", s.cfg.EmbeddingDim, vectors)}
	for _, col := range textColumns {
		values := make([]string, len(rows))
		for i, row := range rows {
			values[i] = col.value(row)
		}
		cols = append(cols, entity.NewColumnVarChar(col.name, values))
	}
	ids, err := s.client.Insert(ctx, s.cfg.MilvusCollection, "", cols...)
	if err != nil {
		return err
	}
	if ids == nil || ids.Type() != entity.FieldTypeInt64 || ids.Len() != len(rows) {
		return fmt.Errorf("Milvus insert did not confirm %d INT64 primary keys; check collection before retrying", len(rows))
	}
	return nil
}
