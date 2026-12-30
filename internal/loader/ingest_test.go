package loader

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dev-support-agent/internal/config"
	"dev-support-agent/internal/rag"
)

// TestDocumentsReadCurrentSource 验证源文件更新后再次读取能取得最新标题和正文。
func TestDocumentsReadCurrentSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "01-接入指南.md")
	for _, title := range []string{"接入指南", "更新版"} {
		body := "# " + title + "\n\n## 第二节\n说明"
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		docs, err := Documents(dir)
		if err != nil || len(docs) != 1 || docs[0] != (Document{ID: "01", Title: title, Category: "接入", Filename: "01-接入指南.md", Content: body}) {
			t.Fatalf("docs=%+v err=%v", docs, err)
		}
	}
}

// TestKnowledgeMatchesPythonSectionCounts 核对各文档的切片数量与 Python 实现一致，并检查错误码章节的元数据。
func TestKnowledgeMatchesPythonSectionCounts(t *testing.T) {
	docs, err := Documents("../../data/knowledge")
	want := []int{7, 5, 17, 7, 5, 5, 4, 9}
	if err != nil || len(docs) != len(want) {
		t.Fatalf("documents=%d err=%v", len(docs), err)
	}
	for i, doc := range docs {
		chunks := doc.chunks()
		if len(chunks) != want[i] {
			t.Errorf("%s: %d chunks, want %d", doc.Filename, len(chunks), want[i])
		}
		if doc.ID == "03" && len(chunks) > 9 {
			c := chunks[9]
			if chunks[0].Section != "错误码手册" || c.DocTitle != "错误码手册" || c.Section != "RATE_LIMIT_EXCEEDED（HTTP 429）" || c.ErrorCode != "RATE_LIMIT_EXCEEDED" || c.Category != "错误码" || c.Version != "v1" {
				t.Fatalf("unexpected metadata: %+v", c)
			}
		}
	}
}

// TestLongSectionUsesOverlappingRuneWindows 验证长章节按字符重叠切分，正文中的错误码不会成为章节标签。
func TestLongSectionUsesOverlappingRuneWindows(t *testing.T) {
	body := strings.Repeat("字", 520) + strings.Repeat("中", 80) + "结尾"
	doc := Document{Title: "指南", Content: "# 指南\n" + body + "\n\n## 签名\nSIGN_INVALID（HTTP 401）"}
	chunks := doc.chunks()
	if len(chunks) != 3 || chunks[0].Content != strings.TrimSuffix(body, "结尾") || chunks[1].Content != strings.Repeat("中", 80)+"结尾" || chunks[2].Content != "## 签名\nSIGN_INVALID（HTTP 401）" || chunks[2].ErrorCode != "" {
		t.Fatalf("unexpected section split: %+v", chunks)
	}
}

// TestIngestPreparesBeforeReplacingCollection 验证向量生成失败或来源为空时在替换集合前终止。
func TestIngestPreparesBeforeReplacingCollection(t *testing.T) {
	db := sql.OpenDB(&metadataDB{})
	defer db.Close()
	failed := errors.New("model unavailable")
	store := rag.New(&config.Config{EmbeddingDim: 1024}, func(context.Context, []string) ([][]float32, error) { return nil, failed })
	if _, _, err := Ingest(t.Context(), "../../data/knowledge", db, store); !errors.Is(err, failed) {
		t.Fatalf("did not propagate embedding error before replacing the collection: %v", err)
	}
	if _, _, err := Ingest(t.Context(), t.TempDir(), db, store); err == nil || errors.Is(err, failed) {
		t.Fatalf("empty source was not rejected: %v", err)
	}
}

// metadataDB 模拟文档表的预处理检查，不提供写入或事务实现。
type metadataDB struct {
	driver.Conn
	prepareErr error
}

// metadataStatement 模拟预处理成功后交给调用方关闭的语句。
type metadataStatement struct{ driver.Stmt }

// Close 模拟释放预处理语句。
func (*metadataStatement) Close() error { return nil }

// Connect 复用当前测试对象作为数据库连接。
func (d *metadataDB) Connect(context.Context) (driver.Conn, error) { return d, nil }

// Driver 满足连接器接口，测试直接通过连接器建立连接。
func (*metadataDB) Driver() driver.Driver { return nil }

// Close 模拟关闭测试连接。
func (*metadataDB) Close() error { return nil }

// Prepare 检查预处理语句的目标表，并按测试需要返回表结构错误。
func (d *metadataDB) Prepare(query string) (driver.Stmt, error) {
	if !strings.Contains(query, "INSERT INTO knowledge_document") {
		return nil, errors.New("expected document upsert")
	}
	if d.prepareErr != nil {
		return nil, d.prepareErr
	}
	return &metadataStatement{}, nil
}

// TestMissingDocumentSchemaPreventsRebuild 验证文档表或列缺失时在生成向量之前中止重建。
func TestMissingDocumentSchemaPreventsRebuild(t *testing.T) {
	for _, reason := range []string{"table does not exist", "unknown column updated_at"} {
		failure := errors.New(reason)
		db := sql.OpenDB(&metadataDB{prepareErr: failure})
		store := rag.New(&config.Config{}, nil)
		_, _, err := Ingest(t.Context(), "../../data/knowledge", db, store)
		db.Close()
		if !errors.Is(err, failure) {
			t.Errorf("missing schema did not stop ingestion before embedding: %v", err)
		}
	}
}

// TestDocumentColumnLimitsUseCharactersAndIncludePrefixes 验证字段上限按字符计算，且主键与路径前缀均占用长度。
func TestDocumentColumnLimitsUseCharactersAndIncludePrefixes(t *testing.T) {
	db := sql.OpenDB(&metadataDB{})
	defer db.Close()
	modelErr := errors.New("embedding called")
	store := rag.New(&config.Config{}, func(context.Context, []string) ([][]float32, error) { return nil, modelErr })
	for _, tc := range []struct{ name, title, field string }{
		{strings.Repeat("a", 61) + "-x.md", "title", "id"},
		{"01-x.md", strings.Repeat("a", 129), "title"},
		{"01-" + strings.Repeat("a", 235) + ".md", "title", "source_path"},
		{strings.Repeat("a", 60) + "-x.md", strings.Repeat("é", 128), ""},
		{"01-" + strings.Repeat("a", 234) + ".md", "title", ""},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, tc.name), []byte("# "+tc.title+"\n## section\nbody"), 0600); err != nil {
			t.Fatal(err)
		}
		_, _, err := Ingest(t.Context(), dir, db, store)
		if tc.field == "" {
			if !errors.Is(err, modelErr) {
				t.Errorf("valid boundary rejected: %v", err)
			}
		} else if err == nil || errors.Is(err, modelErr) || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("expected %s rejection before embedding: %v", tc.field, err)
		}
	}
}
