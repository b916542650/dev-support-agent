package rag

import (
	"slices"
	"strings"
	"sync"
	"testing"

	"dev-support-agent/internal/config"
	"dev-support-agent/internal/rag/rerank"
)

// TestMixedLanguageKeywordSearch 验证中英文分词、大小写归一化和空查询处理。
func TestMixedLanguageKeywordSearch(t *testing.T) {
	corpus := []*Chunk{{Content: "Webhook 回调签名"}, {Content: "RATE_LIMIT_EXCEEDED 限流"}, {Content: "账单"}, {Content: "发票"}, {Content: "密钥"}}
	index, err := buildBM25(corpus)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		q    string
		want int
	}{{"   WEBHOOK \n", 0}, {"回调", 0}, {"rate_limit_exceeded", 1}, {"限流", 1}} {
		got := index.search(test.q)
		if len(got) != 1 || got[0] != corpus[test.want] {
			t.Errorf("query=%q got=%v", test.q, got)
		}
	}
	if len(index.search("unknown")) != 0 || len(index.search("\t\n ")) != 0 {
		t.Error("non-matching term or space generated a hit")
	}
}

// TestFusionDeduplicatesByBodyPreferringVectorMetadata 验证同一正文合并分数并保留向量结果的来源，同分时顺序稳定。
func TestFusionDeduplicatesByBodyPreferringVectorMetadata(t *testing.T) {
	a := &Chunk{Content: "a"}
	b := &Chunk{Content: "b", DocTitle: "vector"}
	c := &Chunk{Content: "c"}
	got := fuse([]*Chunk{a, b}, []*Chunk{c, {Content: "b", DocTitle: "bm25"}})
	if !slices.Equal(got, []*Chunk{b, a, c}) {
		t.Errorf("unexpected fusion order or metadata: %v", got)
	}
}

// TestHitRequiresRankedCandidateAndEitherThreshold 验证必须有重排候选且至少一个分数达到阈值才算命中。
func TestHitRequiresRankedCandidateAndEitherThreshold(t *testing.T) {
	cfg := &config.Config{RAGVecHitThreshold: .45, RAGScoreThreshold: .3}
	for _, test := range []struct {
		vec, score float64
		want       bool
	}{{.45, .1, true}, {.11, .30, true}, {.449, .299, false}, {.91, -1, false}} {
		var ranks []rerank.Result
		if test.score >= 0 {
			ranks = []rerank.Result{{Index: 0, Score: test.score}}
		}
		got := result(cfg, []*Chunk{{Content: "x"}}, test.vec, ranks)
		if got.Hit != test.want || got.Candidates != 1 || (!got.Hit && got.Context != "") || (test.score >= 0 && got.TopScore != test.score) {
			t.Errorf("input=%+v got=%+v", test, got)
		}
	}
}

// TestCompressionBudgetAndCitations 验证低分过滤、字符预算、超长首段保留及引用编号和精度。
func TestCompressionBudgetAndCitations(t *testing.T) {
	chunks := []*Chunk{{Content: strings.Repeat("签", 1799), DocTitle: "鉴权", Section: "算法", Version: "v1"}, {Content: "弱"}, {Content: "界"}, {Content: "满"}}
	ranks := []rerank.Result{{Index: 0, Score: .3759}, {Index: 1, Score: .049}, {Index: 2, Score: .05}, {Index: 3, Score: .05}}
	got := result(&config.Config{}, chunks, .9, ranks)
	if got.Context != "[1] 《鉴权》- 算法\n"+chunks[0].Content+"\n\n[2] 《》- \n界" || len(got.Citations) != 2 || got.Citations[0].Score != .376 || got.Citations[0].Version != "v1" || got.Citations[1].Index != 2 {
		t.Fatalf("context or citations do not match: %+v", got)
	}
	chunks[0].Content = strings.Repeat("张", 1801)
	if got := result(&config.Config{}, chunks, .9, ranks); len(got.Citations) != 1 {
		t.Error("oversized first chunk must be kept")
	}
}

// TestConcurrentQueriesPreserveTop20AndStableTies 验证并发检索在同分时始终返回语料中的前 20 项。
func TestConcurrentQueriesPreserveTop20AndStableTies(t *testing.T) {
	corpus := make([]*Chunk, 50)
	for i := range corpus {
		content := "发票"
		if i < 21 {
			content = "验签"
		}
		corpus[i] = &Chunk{Content: content}
	}
	index, err := buildBM25(corpus)
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for i := 0; i < 8; i++ {
		group.Go(func() {
			if got := index.search("验签"); !slices.Equal(got, corpus[:20]) {
				t.Errorf("expected first 20 equally ranked results, got %v", got)
			}
		})
	}
	group.Wait()
}
