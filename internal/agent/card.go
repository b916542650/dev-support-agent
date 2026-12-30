package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"dev-support-agent/internal/model"
)

// Card 将回答拆成结论、证据和建议步骤，供文本展示和结构化响应共用。
type Card struct {
	Conclusion      string   // 直接回答用户问题的结论
	Evidence, Steps []string // 分别渲染为证据列表和按顺序执行的操作步骤
}

// parseJSON 截取首个左花括号到末个右花括号之间的内容，解析失败时返回 nil。
func parseJSON(raw string) map[string]any {
	start, end := strings.IndexByte(raw, '{'), strings.LastIndexByte(raw, '}')
	var obj map[string]any
	if start < 0 || end < start || json.Unmarshal([]byte(raw[start:end+1]), &obj) != nil {
		return nil
	}
	return obj
}

// normalizeCard 统一模型返回的卡片字段，将单条文本转为列表并去掉空白项。
func normalizeCard(raw map[string]any) *Card {
	list := func(v any) []string {
		fields, _ := v.([]any)
		if s, ok := v.(string); ok {
			fields = []any{s}
		}
		out := []string{}
		for _, field := range fields {
			if text := strings.TrimSpace(fmt.Sprint(field)); text != "" {
				out = append(out, text)
			}
		}
		return out
	}
	c := &Card{Evidence: list(raw["evidence"]), Steps: list(raw["steps"])}
	if v := raw["conclusion"]; v != nil {
		c.Conclusion = strings.TrimSpace(fmt.Sprint(v))
	}
	return c
}

// Render 按结论、证据和编号步骤的顺序生成 Markdown，省略没有内容的段落。
func (c *Card) Render() string {
	var parts []string
	if c.Conclusion != "" {
		parts = append(parts, "**结论**："+c.Conclusion)
	}
	if len(c.Evidence) > 0 {
		parts = append(parts, "**证据**：\n- "+strings.Join(c.Evidence, "\n- "))
	}
	if len(c.Steps) > 0 {
		var b strings.Builder
		b.WriteString("**建议步骤**：")
		for i, s := range c.Steps {
			fmt.Fprintf(&b, "\n%d. %s", i+1, s)
		}
		parts = append(parts, b.String())
	}
	return strings.Join(parts, "\n\n")
}

// Object 将卡片转换为响应字段，便于递归脱敏和缓存。
func (c *Card) Object() map[string]any {
	return map[string]any{"conclusion": c.Conclusion, "evidence": c.Evidence, "steps": c.Steps}
}

// limit 按 Unicode 码点截取前 n 个字符，保留完整的中文字符。
func limit(s string, n int) string { r := []rune(s); return string(r[:min(len(r), n)]) }

// Output 封装单个助手的结果，供编排器汇总回答、记录用量和判断是否建单。
type Output struct {
	Answer                string           // 供用户阅读或传给其他助手的文本
	Card                  *Card            // 可供合并的结构化回答，固定回复可为空
	Evidence              map[string]any   // 工具返回的业务数据，用于解释和工单交接
	Citations             []model.Citation // 回答所依据的文档出处
	NeedTicket, NeedHuman bool             // 分别表示建议建单和需要人工介入，两者均可触发建单
	Tokens                int              // 本次输出计入调用链的词元数
}

// ask 按系统指令和用户输入组装两条消息，交由指定任务的模型处理。
func ask(ctx context.Context, chat model.ChatFunc, task, system, user string, temp float64) (string, int, error) {
	return chat(ctx, task, []model.Message{{Role: "system", Content: system}, {Role: "user", Content: user}}, temp)
}

// generate 调用模型生成卡片，并从诊断结果中读取建单建议。
func generate(ctx context.Context, chat model.ChatFunc, task, system, user string, maxChars int) (Output, error) {
	text, tokens, err := ask(ctx, chat, task, system, user, .2)
	if err != nil {
		return Output{}, err
	}
	raw := parseJSON(text)
	c := normalizeCard(raw)
	// 模型未按约定返回结论时，截取原回复作为结论。
	if c.Conclusion == "" {
		c.Conclusion = limit(strings.TrimSpace(text), maxChars)
	}
	out := Output{Answer: c.Render(), Card: c, Tokens: tokens}
	if task == "diagnose" {
		// 兼容非布尔标记，非零数字、非空字符串或非空容器均视为需要建单。
		switch v := raw["need_ticket"].(type) {
		case bool:
			out.NeedTicket = v
		case string:
			out.NeedTicket = v != ""
		case float64:
			out.NeedTicket = v != 0
		case []any:
			out.NeedTicket = len(v) > 0
		case map[string]any:
			out.NeedTicket = len(v) > 0
		}
	}
	return out, nil
}
