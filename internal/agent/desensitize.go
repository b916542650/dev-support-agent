// Package agent 按用户意图提供文档问答、接口诊断、账单解释、工单创建和回复脱敏能力。
package agent

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maskRule 定义敏感信息的匹配范围、相邻字符限制和替换方式。
type maskRule struct {
	name        string              // 检测结果中使用的类型名
	pattern     *regexp.Regexp      // 定位候选片段的正则表达式
	left, right func(rune) bool     // 相邻字符满足对应条件时排除此候选，未设置则不限制
	replace     func(string) string // 将通过边界检查的片段转换为展示文本
}

// asciiAlnum 判断字符是否为英文字母或半角数字，用于识别密钥前缀的边界。
func asciiAlnum(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// emailChar 判断字符能否出现在邮箱用户名中，避免仅遮盖部分地址。
func emailChar(c rune) bool { return asciiAlnum(c) || strings.ContainsRune("._%+-", c) }

// hexChar 判断字符是否为十六进制数字，用于检查签名边界。
func hexChar(c rune) bool { return strings.ContainsRune("abcdefABCDEF0123456789", c) }

// space 补充 Unicode 分隔符和控制字符，兼容凭据字段中的特殊空白。
const space = `[[:space:]\p{Z}\x{85}\x1c-\x1f]`

// maskAPIKey 保留密钥前七位和后四位，并原样写回正则匹配到的左侧分隔符。
func maskAPIKey(s string) string {
	// 左边界参与匹配，避免无效前缀占用后续合法密钥。分隔符可能占多个字节。
	first, size := utf8.DecodeRuneInString(s)
	if asciiAlnum(first) {
		size = 0
	}
	return s[:size+7] + "****" + s[len(s)-4:]
}

// maskCredential 保留凭据名称、分隔符和空白，用星号替换末尾的凭据值。
func maskCredential(s string) string {
	return strings.TrimRightFunc(s, func(r rune) bool { return !unicode.IsSpace(r) && r != ':' && r != '=' && !(r >= 0x1c && r <= 0x1f) }) + "****"
}

// maskNumber 按字符数保留号码两端，避免按字节截断全角数字。
func maskNumber(left, right int, hidden string) func(string) string {
	return func(s string) string {
		digits := []rune(s)
		return string(digits[:left]) + hidden + string(digits[len(digits)-right:])
	}
}

// maskRules 按替换顺序列出脱敏规则，身份证号先于可能覆盖相同数字的银行卡号处理。
var maskRules = []maskRule{
	{"api_key", regexp.MustCompile("(?:^|[^a-zA-Z0-9])(?:ak|sk)[-_][a-zA-Z0-9_-]{6,}"), nil, nil, maskAPIKey},
	{"secret", regexp.MustCompile("(?i)secret[_-]?key" + space + "*[=:]" + space + "*[a-z0-9]{6,}"), nil, nil, maskCredential},
	{"token", regexp.MustCompile("(?i)bearer" + space + "+[a-z0-9._-]{8,}"), nil, nil, maskCredential},
	{"idcard", regexp.MustCompile(`\p{Nd}{17}[\p{Nd}Xx]`), unicode.IsDigit, unicode.IsDigit, maskNumber(6, 1, "********")},
	{"bankcard", regexp.MustCompile(`\p{Nd}{16,19}`), unicode.IsDigit, unicode.IsDigit, maskNumber(4, 4, "****")},
	{"phone", regexp.MustCompile(`1[3-9]\p{Nd}{9}`), unicode.IsDigit, unicode.IsDigit, maskNumber(3, 4, "****")},
	{"email", regexp.MustCompile("[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+[.][A-Za-z]{2,}"), emailChar, nil, func(s string) string { i := strings.IndexByte(s, '@'); return s[:min(i, 2)] + "***" + s[i:] }},
	{"signature", regexp.MustCompile("[a-fA-F0-9]{32,}"), hexChar, hexChar, func(s string) string { return s[:8] + "…(已脱敏)" }},
}

// apply 逐一检查候选片段的边界，检测模式遇到首个有效匹配即返回，替换模式处理全部匹配。
func (r maskRule) apply(s string, detectOnly bool) (string, bool) {
	var dst strings.Builder
	start := 0
	for _, span := range r.pattern.FindAllStringIndex(s, -1) {
		a, b := span[0], span[1]
		// Go 正则不支持环视，匹配后再检查相邻字符，避免截取长号码中的一段。
		before, _ := utf8.DecodeLastRuneInString(s[:a])
		after, _ := utf8.DecodeRuneInString(s[b:])
		if r.left != nil && r.left(before) || r.right != nil && r.right(after) {
			continue
		}
		if detectOnly {
			return s, true
		}
		dst.WriteString(s[start:a])
		dst.WriteString(r.replace(s[a:b]))
		start = b
	}
	if start == 0 {
		return s, false
	}
	dst.WriteString(s[start:])
	return dst.String(), true
}

// Detect 按规则顺序返回原文命中的敏感信息类型，每种类型最多出现一次。
func Detect(s string) []string {
	out := []string{}
	for _, r := range maskRules {
		if _, ok := r.apply(s, true); ok {
			out = append(out, r.name)
		}
	}
	return out
}

// Mask 依次对上一条规则的输出脱敏，返回处理后的文本。
func Mask(s string) string {
	for _, r := range maskRules {
		s, _ = r.apply(s, false)
	}
	return s
}

// MaskObject 递归复制并脱敏字符串切片、通用切片和字符串键映射中的值，保留键名和其他类型。
func MaskObject(v any) any {
	switch x := v.(type) {
	case string:
		return Mask(x)
	case []string:
		out := make([]string, len(x))
		for i, val := range x {
			out[i] = Mask(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = MaskObject(val)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = MaskObject(val)
		}
		return out
	default:
		return v
	}
}
