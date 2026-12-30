package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"dev-support-agent/internal/config"
)

// perform 构造可选带令牌的 JSON 请求，在内存中执行并记录响应。
func perform(h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// checkResponse 核对状态码和解码后的 JSON 内容，忽略字段顺序和排版差异。
func checkResponse(t *testing.T, w *httptest.ResponseRecorder, status int, expected string) {
	t.Helper()
	var got, want any
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &got) != nil || json.Unmarshal([]byte(expected), &want) != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("want %d %s, got %d %s", status, expected, w.Code, w.Body)
	}
}

// TestPublicAndAuthErrors 验证健康检查、路由错误以及请求体解析、鉴权和字段校验的先后顺序。
func TestPublicAndAuthErrors(t *testing.T) {
	h := NewServer(nil, &config.Config{AppEnv: "test"}, nil, nil, nil, nil)
	for _, path := range []string{"/health", "/api/health"} {
		checkResponse(t, perform(h, "GET", path, "", ""), 200, `{"status":"ok","env":"test","version":"0.1.0"}`)
	}
	for _, c := range []struct {
		method, path, body, token string
		code                      int
		want                      string
	}{
		{"GET", "/api/auth/me", "", "", 401, `{"detail":"未提供凭证"}`},
		{"GET", "/api/auth/me", "", "broken", 401, `{"detail":"凭证无效或已过期"}`},
		{"GET", "/api/chat", "", "", 405, `{"detail":"Method Not Allowed"}`},
		{"POST", "/absent", "", "", 404, `{"detail":"Not Found"}`},
		{"POST", "/api/chat", "{}", "", 401, `{"detail":"未提供凭证"}`},
		{"POST", "/api/chat", "{", "", 422, `{"detail":[{"type":"json_invalid","loc":["body",1],"msg":"JSON decode error","input":{},"ctx":{"error":"Expecting property name enclosed in double quotes"}}]}`},
		{"POST", "/api/auth/login", "", "", 422, `{"detail":[{"type":"missing","loc":["body"],"msg":"Field required","input":null}]}`},
		{"POST", "/api/auth/login", `{"username":false}`, "", 422, `{"detail":[{"type":"string_type","loc":["body","username"],"msg":"Input should be a valid string","input":false},{"type":"missing","loc":["body","password"],"msg":"Field required","input":{"username":false}}]}`},
	} {
		checkResponse(t, perform(h, c.method, c.path, c.body, c.token), c.code, c.want)
	}
	if w := perform(h, "GET", "/api/docs/?a=1", "", ""); w.Code != 307 || !strings.HasSuffix(w.Header().Get("Location"), "/api/docs?a=1") {
		t.Fatal(w)
	}
}

// TestOpenAPIAndRoutes 核对 OpenAPI 操作数量、受保护接口的鉴权要求和内嵌文档页。
func TestOpenAPIAndRoutes(t *testing.T) {
	h := NewServer(nil, nil, nil, nil, nil, nil)
	spec := perform(h, "GET", "/openapi.json", "", "")
	var doc struct{ Paths map[string]map[string]any }
	if spec.Code != 200 || json.Unmarshal(spec.Body.Bytes(), &doc) != nil {
		t.Fatal(spec)
	}
	count := 0
	for path, ops := range doc.Paths {
		for method := range ops {
			count++
			if strings.Contains(path, "health") || path == "/api/auth/login" {
				continue
			}
			w := perform(h, strings.ToUpper(method), path, "", "")
			if w.Code != 401 {
				t.Errorf("%s %s: %d %s", method, path, w.Code, w.Body)
			}
		}
	}
	if count != 23 {
		t.Fatalf("%d operations", count)
	}
	for _, path := range []string{"/docs", "/docs/oauth2-redirect", "/redoc"} {
		if w := perform(h, "GET", path, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "<html") {
			t.Fatal(path, w)
		}
	}
}

// TestCORS 验证预检请求仅允许指定的本地来源，并回显申请的请求头。
func TestCORS(t *testing.T) {
	h := NewServer(nil, nil, nil, nil, nil, nil)
	for _, o := range []string{"http://localhost:5173", "http://127.0.0.1:5173", "http://foreign.invalid"} {
		r := httptest.NewRequest("OPTIONS", "/api/chat", nil)
		r.Header.Set("Origin", o)
		r.Header.Set("Access-Control-Request-Method", "POST")
		r.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if strings.Contains(o, "foreign") {
			if w.Code != 400 || w.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatal(w)
			}
		} else if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != o || w.Header().Get("Access-Control-Allow-Headers") != "authorization,content-type" {
			t.Fatal(w)
		}
	}
}

// TestStarletteHeaders 核对缓存相关响应头、末尾斜杠重定向和私有网络预检错误。
func TestStarletteHeaders(t *testing.T) {
	h := NewServer(nil, nil, nil, nil, nil, nil)
	if w := perform(h, "GET", "/api/health", "", ""); w.Header().Get("Vary") != "Origin" {
		t.Error(w.Header())
	}
	if w := perform(h, "GET", "/api/health///?x=y", "", ""); w.Code != 307 || !strings.HasSuffix(w.Header().Get("Location"), "/api/health?x=y") {
		t.Error(w)
	}
	r := httptest.NewRequest("OPTIONS", "/api/chat", nil)
	r.Header.Set("Origin", "http://localhost:5173")
	r.Header.Set("Access-Control-Request-Method", "QUERY")
	r.Header.Set("Access-Control-Request-Private-Network", "true")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 400 || w.Body.String() != "Disallowed CORS private-network" || !strings.Contains(w.Header().Get("Vary"), "Access-Control-Request-Headers") {
		t.Error(w)
	}
}

// TestEmbeddedBodyAndBearerWhitespace 验证令牌两侧空白的处理以及嵌入字段缺失和传入 null 时的错误定位。
func TestEmbeddedBodyAndBearerWhitespace(t *testing.T) {
	d := &fixtureDB{role: "customer_admin", tenant: "t1"}
	h, token := d.server(t, nil)
	checkResponse(t, perform(h, "POST", "/api/conversations/conv_1/messages", "[]", " "+token+" "), 422, `{"detail":[{"type":"missing","loc":["body","content"],"msg":"Field required","input":null}]}`)
	checkResponse(t, perform(h, "POST", "/api/conversations/conv_1/messages", `{"content":null}`, token), 422, `{"detail":[{"type":"string_type","loc":["body","content"],"msg":"Input should be a valid string","input":null}]}`)
	checkResponse(t, perform(h, "POST", "/api/feedback", `{"conversation_id":"c","message_id":null,"type":null}`, token), 422, `{"detail":[{"type":"string_type","loc":["body","type"],"msg":"Input should be a valid string","input":null}]}`)
}
