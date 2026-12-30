// Package handler 提供兼容 FastAPI 原有接口的 HTTP 路由、身份校验和 SSE 消息推送。
package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"

	"dev-support-agent/internal/auth"
	"dev-support-agent/internal/config"
	"dev-support-agent/internal/memory"
	"dev-support-agent/internal/model"
)

// server 集中管理路由、数据访问和各接口共用的服务依赖。
type server struct {
	mux    *http.ServeMux      // 按请求路径分派到对应的接口
	db     memory.HTTPStore    // 会话、工单和调用链等接口共用的数据访问层
	cfg    *config.Config      // 提供运行环境、鉴权参数和知识文档目录
	runner model.Runner        // 执行完整的智能问答流程
	chat   model.ChatFunc      // 为工作台生成回复建议
	eval   model.EvalFunc      // 运行问答评测
	mask   func(string) string // 对消息或建议中的敏感信息脱敏
}

// request 在单次请求内保存登录用户和通过校验的请求体。
type request struct {
	*http.Request
	*server
	user auth.User      // 通过鉴权后填充，公开接口保留零值
	body map[string]any // 按接口定义解析并校验后的字段
}

// field 读取字符串字段，缺失或类型不符时返回空串。
func (q *request) field(name string) string { v, _ := q.body[name].(string); return v }

// query 取同名查询参数的最后一个值，未提供时返回空串。
func (q *request) query(name string) string {
	v := q.URL.Query()[name]
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

// object 表示接口中字段可变的 JSON 对象。
type object = map[string]any

// action 处理已通过权限和参数校验的请求，返回普通响应或事件流。
type action func(*request) (any, error)

// access 标识路由对登录状态和内部人员身份的要求。
type access int

const (
	public   access = iota // 无需登录
	signedIn               // 要求有效的登录身份
	internal               // 仅允许技术支持和平台管理员访问
)

// route 定义同一路径下某个 HTTP 方法的权限、请求体和处理函数。
type route struct {
	method      string // 与路径共同确定要执行的操作
	requirement access // 区分公开接口、登录用户和内部人员
	body        schema // 为 nil 时跳过请求体解析和校验
	run         action // 通过权限检查和参数校验后调用的处理函数
}

// NewServer 注入业务依赖并注册接口与文档路由，返回可直接挂载的 HTTP 处理器。
func NewServer(db *sql.DB, cfg *config.Config, runner model.Runner, chat model.ChatFunc, eval model.EvalFunc, mask func(string) string) http.Handler {
	if cfg == nil {
		cfg = &config.Config{AppEnv: "dev"}
	}
	s := &server{http.NewServeMux(), memory.HTTPStore{DB: db}, cfg, runner, chat, eval, mask}
	s.registerDocs()
	s.handle("/health", route{"GET", public, nil, health})
	s.handle("/api/health", route{"GET", public, nil, health})
	s.handle("/api/auth/login", route{"POST", public, schema{"username", "password"}, login})
	s.handle("/api/auth/me", route{"GET", signedIn, nil, func(q *request) (any, error) { return q.user, nil }})
	s.handle("/api/chat", route{"POST", signedIn, schema{"message", "conversation_id?"}, chatMessage})
	s.handle("/api/conversations", route{"GET", signedIn, nil, conversations})
	s.handle("/api/conversations/{conv_id}", route{"GET", signedIn, nil, conversation})
	s.handle("/api/conversations/{conv_id}/messages", route{"POST", signedIn, schema{"content"}, customerMessage})
	s.handle("/api/docs", route{"GET", signedIn, nil, documents})
	s.handle("/api/docs/{doc_id}", route{"GET", signedIn, nil, documents})
	s.handle("/api/tickets", route{"GET", signedIn, nil, tickets})
	s.handle("/api/tickets/{ticket_id}", route{"GET", signedIn, nil, ticket})
	s.handle("/api/feedback", route{"POST", signedIn, schema{"conversation_id", "message_id?", "type"}, feedback})
	s.handle("/api/workbench/tickets", route{"GET", internal, nil, workbenchTickets})
	s.handle("/api/workbench/tickets/{ticket_id}", route{"GET", internal, nil, workbenchTicket}, route{"POST", internal, schema{"status?", "assignee?", "note?"}, updateTicket})
	s.handle("/api/workbench/conversations/{conv_id}/suggest_reply", route{"GET", internal, nil, suggestReply})
	s.handle("/api/workbench/conversations/{conv_id}/reply", route{"POST", internal, schema{"content"}, humanReply})
	s.handle("/api/workbench/conversations/{conv_id}/takeover", route{"POST", internal, nil, takeover})
	s.handle("/api/traces", route{"GET", internal, nil, traces})
	s.handle("/api/traces/{trace_id}", route{"GET", internal, nil, trace})
	s.handle("/api/metrics", route{"GET", internal, nil, metrics})
	s.handle("/api/eval/run", route{"POST", internal, nil, evaluate})
	return s
}

// handle 按请求方法选择路由，并根据返回值写入 JSON 或发送 SSE 事件。
func (s *server) handle(path string, routes ...route) {
	s.mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		for _, rt := range routes {
			if rt.method != r.Method {
				continue
			}
			q := &request{Request: r, server: s}
			result, err := q.execute(rt)
			if err != nil {
				respondError(w, err)
				return
			}
			if stream, ok := result.(eventStream); ok {
				stream.send(r.Context(), w)
				return
			}
			writeJSON(w, 200, result)
			return
		}
		methodError(w, routes[0].method)
	})
}

// execute 按原接口的校验顺序处理请求，确保多个错误同时出现时返回相同的首个错误。
func (q *request) execute(rt route) (any, error) {
	// 与 FastAPI 保持一致，JSON 语法错误先于鉴权错误，字段错误则在鉴权后返回。
	var raw any
	var present bool
	var err error
	if rt.body != nil {
		raw, present, err = readBody(q.Request)
		if err != nil {
			return nil, err
		}
	}
	if rt.requirement != public {
		if err = q.authenticate(); err != nil {
			return nil, err
		}
		if rt.requirement == internal && !q.user.Internal() {
			return nil, fail(403, "需要技术支持或管理员权限")
		}
	}
	if rt.body != nil {
		q.body, err = rt.body.validate(raw, present)
		if err != nil {
			return nil, err
		}
	}
	return rt.run(q)
}

// ServeHTTP 先处理跨域请求，再按解码后的路径匹配路由并处理末尾斜杠。
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if cors(w, r) {
		return
	}
	// 主动拒绝中间的空路径段和点路径段，避免 ServeMux 自动清理后重定向。
	path := strings.TrimRight(r.URL.Path, "/")
	if strings.Contains(path, "//") || strings.Contains(path+"/", "/../") || strings.Contains(path+"/", "/./") {
		writeJSON(w, 404, object{"detail": "Not Found"})
		return
	}
	if r.URL.RawPath != "" {
		r = r.Clone(r.Context())
		// 让路由按解码后的路径分段，兼容 Starlette 的匹配方式。
		r.URL.RawPath = ""
	}
	if path != r.URL.Path && path != "" {
		dest := r.Clone(r.Context())
		dest.URL.Path = path
		// 仅当去掉末尾斜杠后能命中路由时才返回 307，保留请求方法和查询参数。
		if _, p := s.mux.Handler(dest); p != "" {
			if dest.URL.Scheme == "" {
				dest.URL.Scheme = "http"
				if r.TLS != nil {
					dest.URL.Scheme = "https"
				}
			}
			dest.URL.Host = r.Host
			w.Header().Set("Location", dest.URL.String())
			w.WriteHeader(307)
			return
		}
	}
	if _, p := s.mux.Handler(r); p == "" {
		writeJSON(w, 404, object{"detail": "Not Found"})
		return
	}
	s.mux.ServeHTTP(w, r)
}

// methodError 返回 405，并用 Allow 响应头列出允许的方法。
func methodError(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeJSON(w, 405, object{"detail": "Method Not Allowed"})
}

// cors 设置跨域响应头，返回值表示是否已完成预检响应。
func cors(w http.ResponseWriter, r *http.Request) bool {
	h := w.Header()
	h.Add("Vary", "Origin")
	origin := r.Header.Get("Origin")
	if r.Header.Values("Origin") == nil {
		return false
	}
	allowed := origin == "http://localhost:5173" || origin == "http://127.0.0.1:5173"
	h.Set("Access-Control-Allow-Credentials", "true")
	if allowed {
		h.Set("Access-Control-Allow-Origin", origin)
	}
	method := r.Header.Get("Access-Control-Request-Method")
	if r.Method != "OPTIONS" || r.Header.Values("Access-Control-Request-Method") == nil {
		return false
	}
	const methods = "DELETE, GET, HEAD, OPTIONS, PATCH, POST, PUT, QUERY"
	h.Set("Vary", "Origin, Access-Control-Request-Method, Access-Control-Request-Headers, Access-Control-Request-Private-Network")
	h.Set("Access-Control-Allow-Methods", methods)
	h.Set("Access-Control-Max-Age", "600")
	if v := r.Header.Get("Access-Control-Request-Headers"); v != "" {
		h.Set("Access-Control-Allow-Headers", v)
	}
	// 汇总所有不符合条件的预检项，保持原接口的错误顺序。
	var denied []string
	if !allowed {
		denied = append(denied, "origin")
	}
	if !slices.Contains(strings.Split(methods, ", "), method) {
		denied = append(denied, "method")
	}
	if r.Header.Values("Access-Control-Request-Private-Network") != nil {
		denied = append(denied, "private-network")
	}
	h.Set("Content-Type", "text/plain; charset=utf-8")
	if len(denied) > 0 {
		w.WriteHeader(400)
		w.Write([]byte("Disallowed CORS " + strings.Join(denied, ", ")))
	} else {
		w.Write([]byte("OK"))
	}
	return true
}

// problem 携带可直接向客户端返回的 HTTP 状态码和错误详情。
type problem struct {
	status int // 写入响应头的 HTTP 状态码
	detail any // 业务错误为文本，参数错误为逐项详情
}

// Error 以 HTTP 状态文本表示错误，具体详情由响应层编码。
func (p *problem) Error() string { return http.StatusText(p.status) }

// fail 用状态码和详情构造接口错误。
func fail(code int, detail any) error { return &problem{code, detail} }

// unavailable 表示当前接口依赖的服务尚未配置。
var unavailable = errors.New("required service is unavailable")

// respondError 返回已知错误的详情，遇到内部错误时仅记录错误类型并返回通用提示。
func respondError(w http.ResponseWriter, err error) {
	var p *problem
	if errors.As(err, &p) {
		writeJSON(w, p.status, object{"detail": p.detail})
		return
	}
	log.Printf("HTTP request failed (%T)", err)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(500)
	w.Write([]byte("Internal Server Error"))
}

// writeJSON 在发送响应头前完成 JSON 编码，编码失败时仍可返回错误状态。
func writeJSON(w http.ResponseWriter, status int, result any) {
	data, err := json.Marshal(result)
	if err != nil {
		respondError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(data)
}

// health 返回服务状态、运行环境和版本号。
func health(q *request) (any, error) {
	return object{"status": "ok", "env": q.cfg.AppEnv, "version": "0.1.0"}, nil
}

// login 根据用户名校验密码，成功后返回访问令牌和用户资料。
func login(q *request) (any, error) {
	if q.db.DB == nil {
		return nil, unavailable
	}
	u, hash, err := q.db.LoginUser(q.Context(), q.field("username"))
	// 用户名不存在和密码错误共用同一响应，避免暴露账号是否存在。
	if errors.Is(err, sql.ErrNoRows) || err == nil && !auth.VerifyPassword(q.field("password"), hash) {
		return nil, fail(401, "用户名或密码错误")
	}
	if err != nil {
		return nil, err
	}
	token, err := auth.Sign(q.cfg, u)
	return object{"access_token": token, "token_type": "bearer", "user": u}, err
}

// authenticate 校验 Bearer 令牌，并按用户标识重新查询当前角色和所属租户。
func (q *request) authenticate() error {
	scheme, raw, _ := strings.Cut(q.Header.Get("Authorization"), " ")
	raw = strings.TrimSpace(raw)
	if !strings.EqualFold(scheme, "bearer") || raw == "" {
		return fail(401, "未提供凭证")
	}
	id, err := auth.Subject(q.cfg, raw)
	if err != nil {
		return fail(401, "凭证无效或已过期")
	}
	if q.db.DB == nil {
		return unavailable
	}
	q.user, err = q.db.CurrentUser(q.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(401, "用户不存在")
	}
	return err
}
