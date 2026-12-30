package rerank

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"dev-support-agent/internal/config"
)

// TestDashScopeScoresSingleCandidate 验证单个候选仍会携带鉴权信息请求评分，且无需回传正文。
func TestDashScopeScoresSingleCandidate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string
			Input struct {
				Query     string
				Documents []string
			}
			Parameters struct {
				N      int   `json:"top_n"`
				Return *bool `json:"return_documents"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
			r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-key" ||
			body.Model != "gte-rerank-v2" || body.Input.Query != "签名" ||
			len(body.Input.Documents) != 1 || body.Input.Documents[0] != "签名算法" ||
			body.Parameters.N != 5 || body.Parameters.Return == nil || *body.Parameters.Return {
			t.Errorf("bad request %+v: %v", body, err)
		}
		fmt.Fprint(w, `{"output":{"results":[{"index":0,"relevance_score":0.3046}]}}`)
	}))
	defer srv.Close()
	scores, err := Rank(t.Context(), &config.Config{APIKey: "test-key", RerankURL: srv.URL, RerankModel: "gte-rerank-v2"}, "签名", []string{"签名算法"})
	if err != nil || len(scores) != 1 || scores[0].Index != 0 || scores[0].Score != 0.3046 {
		t.Fatalf("scores=%v err=%v", scores, err)
	}
}

// TestRejectInvalidDocumentIndex 验证服务返回越界下标时拒绝该结果。
func TestRejectInvalidDocumentIndex(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"output":{"results":[{"index":1,"relevance_score":0.9}]}}`)
	}))
	defer srv.Close()
	if _, err := Rank(t.Context(), &config.Config{RerankURL: srv.URL}, "q", []string{"one"}); err == nil {
		t.Fatal("unexpected index accepted")
	}
}

// TestDashScopeNonOKProducesNoRankedCandidates 验证非 200 响应按空结果处理。
func TestDashScopeNonOKProducesNoRankedCandidates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"code":"AccessDenied","message":"Forbidden"}`)
	}))
	defer srv.Close()
	got, err := Rank(t.Context(), &config.Config{RerankURL: srv.URL}, "q", []string{"doc"})
	if len(got) > 0 || err != nil {
		t.Fatalf("DashScope error response must match Python's empty results, got %v %v", got, err)
	}
}
