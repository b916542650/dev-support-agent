// Package loader 读取本地 Markdown 文档，按章节切分并导入知识库。
package loader

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"dev-support-agent/internal/rag"
)

// Document 表示文档中心展示和知识库切分共用的源文档。
type Document struct {
	ID       string `json:"id"`       // 文件名去掉扩展名后首个连字符之前的部分
	Title    string `json:"title"`    // 优先取首行一级标题，缺失时使用不含扩展名的文件名
	Category string `json:"category"` // 按文档编号映射的业务分类
	Filename string `json:"filename"` // 含扩展名的文件名，不含目录
	Content  string `json:"content"`  // 统一换行符后的完整 Markdown 原文
}

// categories 按文件名中的编号映射文档分类，未登记的编号归入“其它”。
var categories = map[string]string{
	"01": "接入", "02": "鉴权", "03": "错误码", "04": "回调",
	"05": "限流", "06": "计费", "07": "数据质量", "08": "FAQ",
}

// Documents 每次按文件名顺序读取指定目录下的 Markdown 文件，不递归读取子目录。
// 目录不存在时返回空列表，文件无法读取或编码无效时返回错误。
func Documents(dir string) ([]Document, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	docs := make([]Document, 0)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(raw) {
			return nil, fmt.Errorf("%s is not UTF-8", name)
		}
		// 将不同平台的换行符统一为 LF，保证标题识别和切分位置一致。
		content := strings.ReplaceAll(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\r", "\n")
		stem := strings.TrimSuffix(name, ".md")
		id, _, _ := strings.Cut(stem, "-")
		title := stem
		first, _, _ := strings.Cut(content, "\n")
		// 仅使用首行的一级标题，缺失时沿用去掉扩展名的文件名。
		if h, ok := strings.CutPrefix(first, "# "); ok {
			title = strings.TrimSpace(h)
		}
		category := categories[id]
		if category == "" {
			category = "其它"
		}
		docs = append(docs, Document{ID: id, Title: title, Category: category, Filename: name, Content: content})
	}
	return docs, nil
}

// errorCode 从章节标题开头提取紧邻全角左括号的错误码，首字符须为大写字母，后接至少一个大写字母或下划线。
var errorCode = regexp.MustCompile(`^([A-Z][A-Z_]+)（`)

// chunks 先按二级标题划分章节，再按字符窗口切分长章节。
// 首个二级标题前的正文以文档标题作为章节名。
func (d Document) chunks() []*rag.Chunk {
	// 每片最多 600 个字符，相邻窗口重叠 80 个字符以保留边界处的上下文。
	const maxChars, overlap = 600, 80
	var chunks []*rag.Chunk
	section := d.Title
	var lines []string
	flush := func() {
		body := []rune(strings.TrimSpace(strings.Join(lines, "\n")))
		lines = nil
		code := ""
		if match := errorCode.FindStringSubmatch(section); match != nil {
			code = match[1]
		}
		for len(body) > 0 {
			piece := body[:min(maxChars, len(body))]
			chunks = append(chunks, &rag.Chunk{
				DocTitle: d.Title, Category: d.Category, Section: section, ErrorCode: code, Version: "v1",
				Content: strings.TrimSpace(string(piece)),
			})
			if len(body) <= maxChars {
				break
			}
			body = body[maxChars-overlap:]
		}
	}
	for line := range strings.SplitSeq(d.Content, "\n") {
		if strings.HasPrefix(line, "# ") {
			continue
		}
		// 先结束上一节，再把二级标题本身写入新一节的正文。
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			flush()
			section = strings.TrimSpace(heading)
		}
		lines = append(lines, line)
	}
	flush()
	return chunks
}
