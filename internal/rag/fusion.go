// Package rag 融合 Milvus 向量检索与 BM25 关键词检索，重排后生成带引用的上下文。
package rag

import "sort"

// recallLimit 限制每路检索返回的候选数，融合后仍可能超过此值。
const recallLimit = 20

// Chunk 保存检索片段的正文和来源信息，字段名与 Milvus 文本列对应。
type Chunk struct {
	Content   string `milvus:"name:content"`    // 向量化、分词及去重共用的正文
	DocTitle  string `milvus:"name:doc_title"`  // 引用中显示的来源文档标题
	Section   string `milvus:"name:section"`    // 引用中显示的章节标题
	Category  string `milvus:"name:category"`   // 从源文档继承的业务分类
	ErrorCode string `milvus:"name:error_code"` // 向量检索可选的精确过滤条件
	Version   string `milvus:"name:version"`    // 引用对应的文档版本
}

// fuse 按正文去重并用 RRF 累加两路排名分数。
// 先遍历向量结果，重复正文保留首次出现的元数据，同分时也按首次出现顺序排列。
func fuse(vector, keyword []*Chunk) []*Chunk {
	scores := make(map[string]float64)
	var out []*Chunk
	for _, ranking := range [][]*Chunk{vector, keyword} {
		for i, chunk := range ranking {
			if _, exists := scores[chunk.Content]; !exists {
				out = append(out, chunk)
			}
			// 排名从 1 开始，平滑常数 60 用于减小相邻名次的分差。
			scores[chunk.Content] += 1.0 / float64(60+i+1)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return scores[out[i].Content] > scores[out[j].Content] })
	return out
}
