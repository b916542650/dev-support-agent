package rag

import (
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/go-ego/gse"
)

// dictionary 按需加载简体中文分词词典，所有索引共享首次加载的结果或错误。
var dictionary = sync.OnceValues(func() (*gse.Segmenter, error) {
	seg, err := gse.NewEmbed("zh_s")
	return &seg, err
})

// bm25 保存语料的分词统计，索引建成后可供多个查询只读共享。
type bm25 struct {
	seg       *gse.Segmenter     // 建索引和处理查询时共用的分词器
	docs      []bm25Doc          // 按原始语料顺序保存的片段统计
	idf       map[string]float64 // 词元的逆文档频率
	avgLength float64            // 按词元数计算的平均片段长度
}

// bm25Doc 记录单个片段的词频与长度，避免查询时重复分词。
type bm25Doc struct {
	chunk     *Chunk         // 命中时返回的原始片段
	frequency map[string]int // 每个词元在当前片段中的出现次数
	length    int            // 包含重复词元的总数
}

// tokenize 将文本统一转为小写后分词，剔除纯空白词元。
func (idx *bm25) tokenize(text string) []string {
	words := idx.seg.Cut(strings.ToLower(text), true)
	tokens := words[:0]
	for _, word := range words {
		if strings.TrimSpace(word) != "" {
			tokens = append(tokens, word)
		}
	}
	return tokens
}

// buildBM25 统计文档频率并按 BM25Okapi 的规则修正高频词权重。
func buildBM25(corpus []*Chunk) (*bm25, error) {
	seg, err := dictionary()
	if err != nil {
		return nil, err
	}
	idx := &bm25{seg: seg, idf: make(map[string]float64)}
	df := make(map[string]int)
	var terms []string
	for _, chunk := range corpus {
		words := idx.tokenize(chunk.Content)
		doc := bm25Doc{chunk: chunk, frequency: make(map[string]int), length: len(words)}
		for _, word := range words {
			if df[word] == 0 {
				terms = append(terms, word)
			}
			// 同一片段中重复出现的词只计一次文档频率。
			if doc.frequency[word] == 0 {
				df[word]++
			}
			doc.frequency[word]++
		}
		idx.avgLength += float64(doc.length)
		idx.docs = append(idx.docs, doc)
	}
	if len(terms) == 0 {
		return idx, nil
	}
	idx.avgLength /= float64(len(corpus))
	var sum float64
	for _, term := range terms {
		n := df[term]
		idx.idf[term] = math.Log(float64(len(corpus)-n)+.5) - math.Log(float64(n)+.5)
		sum += idx.idf[term]
	}
	// 与 rank_bm25 一致，将负权重替换为平均逆文档频率的四分之一。
	for term, idf := range idx.idf {
		if idf < 0 {
			idx.idf[term] = .25 * sum / float64(len(terms))
		}
	}
	return idx, nil
}

// search 只返回得分为正的片段，同分时保留语料顺序。
func (idx *bm25) search(query string) []*Chunk {
	if idx.avgLength == 0 {
		return nil
	}
	// k1 控制词频增长对得分的影响，b 控制文档长度归一化的强度。
	const k1, b = 1.5, .75
	words := idx.tokenize(query)
	scores := make([]float64, len(idx.docs))
	var order []int
	for i, doc := range idx.docs {
		norm := k1 * (1 - b + b*float64(doc.length)/idx.avgLength)
		for _, word := range words {
			freq := float64(doc.frequency[word])
			scores[i] += idx.idf[word] * (freq * (k1 + 1) / (freq + norm))
		}
		if scores[i] > 0 {
			order = append(order, i)
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return scores[order[i]] > scores[order[j]] })
	var hits []*Chunk
	for _, i := range order[:min(recallLimit, len(order))] {
		hits = append(hits, idx.docs[i].chunk)
	}
	return hits
}
