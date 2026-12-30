package rag

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"dev-support-agent/internal/config"
	"dev-support-agent/internal/model"
	"dev-support-agent/internal/rag/rerank"
)

// result 根据向量相似度和重排分数判断是否命中，按重排顺序拼接正文并同步生成引用。
func result(cfg *config.Config, candidates []*Chunk, topVec float64, ranks []rerank.Result) model.SearchResult {
	out := model.SearchResult{Candidates: len(candidates), Citations: []model.Citation{}}
	// 没有重排结果时只返回候选数，向量分数再高也不算命中。
	if len(ranks) == 0 {
		return out
	}
	out.TopScore = ranks[0].Score
	// 向量最高分和重排首项分数只需有一项达到阈值。
	out.Hit = topVec >= cfg.RAGVecHitThreshold || out.TopScore >= cfg.RAGScoreThreshold
	if !out.Hit {
		return out
	}

	used := 0
	var blocks []string
	for _, rank := range ranks {
		// 命中后仍过滤相关性低于 0.05 的片段，避免将弱相关内容带入上下文。
		if rank.Score < .05 {
			continue
		}
		chunk := candidates[rank.Index]
		// 正文预算为 1800 个字符，不计标题与编号，首个合格片段即使超长也完整保留。
		used += utf8.RuneCountInString(chunk.Content)
		if used > 1800 && len(blocks) > 0 {
			break
		}
		n := len(blocks) + 1
		blocks = append(blocks, fmt.Sprintf("[%d] 《%s》- %s\n%s", n, chunk.DocTitle, chunk.Section, chunk.Content))
		// 直接将原始浮点数舍入到三位小数，与 Python 的引用分数保持一致。
		score, _ := strconv.ParseFloat(strconv.FormatFloat(rank.Score, 'f', 3, 64), 64)
		out.Citations = append(out.Citations, model.Citation{Index: n, DocTitle: chunk.DocTitle, Section: chunk.Section, Version: chunk.Version, Score: score})
	}
	out.Context = strings.Join(blocks, "\n\n")
	return out
}
