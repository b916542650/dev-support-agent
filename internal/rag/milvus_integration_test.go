package rag

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"dev-support-agent/internal/config"

	"github.com/google/uuid"
	"github.com/milvus-io/milvus-sdk-go/v2/client"
	"github.com/milvus-io/milvus-sdk-go/v2/entity"
)

// TestMilvusRoundTrip 在 TEST_MILVUS_ADDR 指定的隔离实例中验证建库、导入、过滤和检索。
// 向量生成与重排均由本地测试替身提供。
func TestMilvusRoundTrip(t *testing.T) {
	addr := os.Getenv("TEST_MILVUS_ADDR")
	if addr == "" {
		t.Skip("set TEST_MILVUS_ADDR to run the isolated Milvus integration test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input struct{ Documents []string } }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Input.Documents) == 0 {
			t.Errorf("rerank input: %+v, %v", req, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"output":{"results":[{"index":0,"relevance_score":0.8}]}}`)
	}))
	defer server.Close()
	name := fmt.Sprintf("test_knowledge_%x", uuid.New().NodeID())
	cfg := &config.Config{MilvusAddr: addr, MilvusCollection: name, EmbeddingDim: 1024, RAGScoreThreshold: .3, RAGVecHitThreshold: .45, RerankURL: server.URL}
	store := New(cfg, func(_ context.Context, texts []string) ([][]float32, error) {
		vectors := make([][]float32, len(texts))
		for i, text := range texts {
			v := make([]float32, 1024)
			if text == "签名" || text == "missing" {
				v[0] = 1
			} else {
				v[1] = 1
			}
			vectors[i] = v
		}
		return vectors, nil
	})
	defer store.Close()
	if err := store.connect(ctx); err != nil {
		t.Fatal(err)
	}
	if exists, err := store.client.HasCollection(ctx, name); err != nil || exists {
		t.Fatalf("expected fresh collection, exists=%v, err=%v", exists, err)
	}
	// 使用独立的清理期限，避免测试超时后残留集合。
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		if err := store.client.DropCollection(cleanup, name); err != nil {
			t.Errorf("clean up %s: %v", name, err)
		}
	}()
	if err := store.Ensure(ctx, false); err != nil {
		t.Fatal(err)
	}
	empty, err := store.Search(ctx, "missing", "")
	if err != nil || empty.Hit || empty.Candidates != 0 {
		t.Fatalf("empty collection: %+v %v", empty, err)
	}
	rows := []*Chunk{
		{Content: "签名", DocTitle: "鉴权", Section: "验签", Version: "v1", ErrorCode: "SIGN_INVALID"},
		{Content: "限流", DocTitle: "错误码", Section: "429", Version: "v1", ErrorCode: "RATE_LIMIT_EXCEEDED"},
		{Content: "回调"}, {Content: "账单"}, {Content: "发票"},
	}
	if err := store.Rebuild(ctx, [][]*Chunk{rows}); err != nil {
		t.Fatal(err)
	}
	// 写入后以强一致性读取主键，检查数量与唯一性。
	resultSet, err := store.client.Query(ctx, name, nil, "pk >= 0", []string{"pk"}, client.WithLimit(20), client.WithSearchQueryConsistencyLevel(entity.ClStrong))
	if err != nil {
		t.Fatal(err)
	}
	ids, ok := resultSet.GetColumn("pk").(*entity.ColumnInt64)
	if !ok || ids.Len() != len(rows) {
		t.Fatalf("unexpected primary keys: %v", resultSet)
	}
	unique := map[int64]bool{}
	for _, id := range ids.Data() {
		if unique[id] || id < 0 {
			t.Fatalf("invalid primary keys: %v", ids.Data())
		}
		unique[id] = true
	}
	db, idx, err := store.corpus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := idx.search("限流"); len(got) != 1 || got[0].ErrorCode != "RATE_LIMIT_EXCEEDED" {
		t.Fatalf("BM25 results: %+v", got)
	}
	query := make([]float32, 1024)
	query[0] = 1
	hits, _, err := store.vectorSearch(ctx, db, query, "RATE_LIMIT_EXCEEDED")
	if err != nil || len(hits) != 1 || hits[0].Content != "限流" {
		t.Fatalf("filtered results: %+v, %v", hits, err)
	}
	got, err := store.Search(ctx, "missing", "UNKNOWN")
	if err != nil || !got.Hit || got.Candidates != 5 || got.Context != "[1] 《鉴权》- 验签\n签名" {
		t.Fatalf("fallback result: %+v, %v", got, err)
	}
}
