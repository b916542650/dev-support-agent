package loader

import (
	"context"
	"database/sql"
	"fmt"
	"path"
	"time"
	"unicode/utf8"

	"dev-support-agent/internal/rag"
)

// Ingest 全量重建 Milvus 集合，确认写入后再用一个 MySQL 事务登记本次导入的文档。
// 两处写入不在同一事务中，元数据提交失败时已重建的集合仍然生效。
func Ingest(ctx context.Context, dir string, db *sql.DB, store *rag.Store) (docs, chunks int, err error) {
	documents, err := Documents(dir)
	if err != nil {
		return 0, 0, err
	}
	groups := make([][]*rag.Chunk, len(documents))
	for i, d := range documents {
		if err := d.validateMetadata(); err != nil {
			return 0, 0, err
		}
		groups[i] = d.chunks()
		chunks += len(groups[i])
	}
	// 已有文档只更新内容相关字段，保留发布状态、版本及创建时间。
	const upsert = `INSERT INTO knowledge_document
  (id, title, category, version, status, source_path, chunk_count, updated_at)
  VALUES (?, ?, ?, 'v1', 'published', ?, ?, ?)
  ON DUPLICATE KEY UPDATE title=VALUES(title), category=VALUES(category),
  source_path=VALUES(source_path), chunk_count=VALUES(chunk_count)`
	// 利用 MySQL 预处理提前发现表或列缺失，避免删掉旧集合后才发现结构错误。
	stmt, err := db.PrepareContext(ctx, upsert)
	if err != nil {
		return 0, 0, fmt.Errorf("check knowledge_document schema: %w", err)
	}
	defer stmt.Close()
	if err := store.Rebuild(ctx, groups); err != nil {
		return 0, 0, fmt.Errorf("rebuild knowledge collection: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	// 在事务中复用已检查的语句，任一文档登记失败都会回滚本批元数据。
	register := tx.StmtContext(ctx, stmt)
	for i, d := range documents {
		if _, err := register.ExecContext(ctx, d.recordID(), d.Title, d.Category, d.sourcePath(), len(groups[i]), time.Now().UTC()); err != nil {
			return 0, 0, fmt.Errorf("register %s: %w", d.Filename, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return len(documents), chunks, nil
}

// recordID 为文件编号添加文档表主键前缀。
func (d Document) recordID() string { return "doc_" + d.ID }

// sourcePath 返回文档表约定的相对路径，与本次读取的本地目录无关。
func (d Document) sourcePath() string { return path.Join("data", "knowledge", d.Filename) }

// validateMetadata 按 MySQL 字符数限制检查实际写入值，包含主键和来源路径的前缀。
func (d Document) validateMetadata() error {
	for _, field := range []struct {
		name, value string
		limit       int
	}{
		{"id", d.recordID(), 64}, {"title", d.Title, 128}, {"category", d.Category, 64}, {"source_path", d.sourcePath(), 255},
	} {
		if n := utf8.RuneCountInString(field.value); n > field.limit {
			return fmt.Errorf("%s: knowledge_document.%s has %d characters, maximum %d", d.Filename, field.name, n, field.limit)
		}
	}
	return nil
}
