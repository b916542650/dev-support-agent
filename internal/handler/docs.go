package handler

import (
	"embed"
	"net/http"

	"dev-support-agent/internal/loader"
)

// apiDocs 嵌入通过 TestClient 从原 FastAPI 应用提取的接口定义和文档页面。
//
//go:embed openapi.json swagger.html redoc.html oauth2-redirect.html
var apiDocs embed.FS

// registerDocs 注册内嵌文档资源，仅允许通过 GET 和 HEAD 访问。
func (s *server) registerDocs() {
	for path, file := range map[string]string{"/openapi.json": "openapi.json", "/docs": "swagger.html", "/redoc": "redoc.html", "/docs/oauth2-redirect": "oauth2-redirect.html"} {
		data, err := apiDocs.ReadFile(file)
		if err != nil {
			panic(err)
		}
		s.mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" && r.Method != "HEAD" {
				methodError(w, "GET, HEAD")
				return
			}
			if file == "openapi.json" {
				w.Header().Set("Content-Type", "application/json")
			} else {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
			}
			w.Write(data)
		})
	}
}

// documents 按文档标识返回知识库全文，未指定标识时仅列出文档摘要字段。
func documents(q *request) (any, error) {
	docs, err := loader.Documents(q.cfg.KnowledgeDir)
	if err != nil {
		return nil, err
	}
	id := q.PathValue("doc_id")
	list := make([]object, 0, len(docs))
	for _, d := range docs {
		if id != "" && id == d.ID {
			return d, nil
		}
		list = append(list, object{"id": d.ID, "title": d.Title, "filename": d.Filename, "category": d.Category})
	}
	if id != "" {
		return nil, fail(404, "文档不存在")
	}
	return object{"documents": list}, nil
}
