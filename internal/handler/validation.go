package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"
)

// schema 按声明顺序列出字符串字段，后缀 ? 表示允许省略或传入 null。
type schema []string

// validation 按 Pydantic 的格式记录错误类型、位置、提示和原始输入。
func validation(kind, msg string, input any, loc ...any) object {
	return object{"type": kind, "loc": loc, "msg": msg, "input": input}
}

// validate 检查请求体结构并按字段声明顺序收集错误，统一返回 422。
func (s schema) validate(raw any, present bool) (object, error) {
	data, ok := raw.(object)
	// 单独嵌入的 content 字段缺失时，错误位置应指向字段本身。
	embedded := len(s) == 1 && s[0] == "content"
	if !embedded && !present {
		return nil, fail(422, []object{validation("missing", "Field required", nil, "body")})
	}
	if !embedded && !ok {
		return nil, fail(422, []object{validation("model_attributes_type", "Input should be a valid dictionary or object to extract fields from", raw, "body")})
	}
	var issues []object
	for _, field := range s {
		key, optional := strings.CutSuffix(field, "?")
		v, found := data[key]
		if optional && v == nil {
			continue
		}
		if !found {
			input := raw
			if embedded {
				input = nil
			}
			issues = append(issues, validation("missing", "Field required", input, "body", key))
		} else if _, ok := v.(string); !ok {
			issues = append(issues, validation("string_type", "Input should be a valid string", v, "body", key))
		}
	}
	if len(issues) > 0 {
		return nil, fail(422, issues)
	}
	return data, nil
}

// readBody 按媒体类型解析请求体，并以独立的布尔值区分空请求体和 JSON 的 null。
func readBody(r *http.Request) (any, bool, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, false, fail(400, "There was an error parsing the body")
	}
	if len(b) == 0 {
		return nil, false, nil
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	// 非 JSON 内容原样交给字段校验，避免误报 JSON 语法错误。
	if ct != "application/json" && !(strings.HasPrefix(ct, "application/") && strings.HasSuffix(ct, "+json")) {
		return string(b), true, nil
	}
	b = bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})
	if !utf8.Valid(b) {
		return nil, false, fail(400, "There was an error parsing the body")
	}
	var value any
	if err := json.Unmarshal(b, &value); err != nil {
		return nil, false, jsonError(b, err)
	}
	return value, true, nil
}

// jsonError 将 Go 的 JSON 语法错误转换为兼容 Python 的提示和字符偏移量。
func jsonError(b []byte, err error) error {
	index := len(b)
	var syn *json.SyntaxError
	if errors.As(err, &syn) && !strings.Contains(err.Error(), "unexpected end") {
		index = int(syn.Offset) - 1
	}
	prefix := strings.TrimSpace(string(b[:index]))
	desc := "Expecting value"
	switch {
	case strings.Contains(err.Error(), "after top-level value"):
		desc = "Extra data"
	case strings.Contains(err.Error(), "object key:value pair"), strings.Contains(err.Error(), "array element") && !strings.Contains(err.Error(), "beginning"):
		desc = "Expecting ',' delimiter"
	case strings.Contains(err.Error(), "after object key"):
		desc = "Expecting ':' delimiter"
	case strings.Contains(err.Error(), "object key string"), strings.HasSuffix(prefix, "{"):
		desc = "Expecting property name enclosed in double quotes"
	case strings.Contains(err.Error(), "string escape"):
		desc = "Invalid \\escape"
		index--
	case index == len(b):
		// 输入提前结束时回溯未闭合字符串的起始引号，忽略已转义的引号。
		inString, escaped := false, false
		start := 0
		for i, c := range b {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = !inString
				if inString {
					start = i
				}
			}
		}
		if inString {
			index = start
			desc = "Unterminated string starting at"
		} else if strings.HasSuffix(prefix, ",") && strings.LastIndex(prefix, "{") > strings.LastIndex(prefix, "[") {
			desc = "Expecting property name enclosed in double quotes"
		} else if strings.HasSuffix(prefix, "\"") && strings.LastIndex(prefix, ":") < strings.LastIndex(prefix, "{") {
			desc = "Expecting ':' delimiter"
		} else if prefix != "" && !strings.ContainsAny(prefix[len(prefix)-1:], ":[,") {
			desc = "Expecting ',' delimiter"
		}
	}
	// Go 提供字节偏移，原接口按 Unicode 码点报告出错位置。
	issue := validation("json_invalid", "JSON decode error", object{}, "body", utf8.RuneCount(b[:index]))
	issue["ctx"] = object{"error": desc}
	return fail(422, []object{issue})
}
