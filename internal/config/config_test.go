package config

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dev-support-agent/internal/model"
	"github.com/go-sql-driver/mysql"
)

// TestCompatibleConfig 覆盖旧版默认地址、分项配置、连接串互斥和敏感参数的错误提示。
func TestCompatibleConfig(t *testing.T) {
	values := map[string]string{"MYSQL_PASSWORD": "p/@ss:word", "TOOL_TIMEOUT_SECONDS": "1.25"}
	read := func(k string) string { return values[k] }
	c, err := parse(read)
	if err != nil {
		t.Fatal(err)
	}
	db, err := mysql.ParseDSN(c.MySQLDSN)
	if err != nil || db.Addr != "127.0.0.1:3307" || db.Passwd != values["MYSQL_PASSWORD"] || !db.ParseTime || c.MilvusAddr != "localhost:19531" || c.RedisURL != "redis://localhost:6380/0" || c.Addr != ":8000" || c.JWTExpireMinutes != 720 || c.ToolTimeout != 1250*time.Millisecond || c.EmbeddingDim != 1024 {
		t.Fatal("Python defaults or address handling changed")
	}
	values["MYSQL_DSN"] = "a:secret@tcp(m:3306)/example"
	if _, err = parse(read); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("must report conflict without credentials")
	}
	delete(values, "MYSQL_PASSWORD")
	values["MILVUS_ADDR"] = "vec:19530"
	values["REDIS_ADDR"] = "cache:6379"
	values["REDIS_DB"] = "2"
	c, err = parse(read)
	if err != nil || c.RedisURL != "redis://cache:6379/2" || c.MilvusAddr != "vec:19530" || !strings.Contains(c.MySQLDSN, "parseTime=true") {
		t.Fatal("reference DSN handling", err)
	}
	values["MILVUS_URI"] = "http://other:19531"
	if _, err = parse(read); err == nil {
		t.Fatal("ambiguous vector store")
	}
	delete(values, "MILVUS_URI")
	values["EMBEDDING_DIM"] = "0"
	if _, err = parse(read); err == nil {
		t.Fatal("invalid dimensions")
	}
}

// TestModels 用本地服务核对模型分流、请求参数、用量统计及向量格式。
func TestModels(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Error("missing credentials")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/chat/completions":
			// 先返回一次限流，再验证重试仍使用小模型。最后一次参数错误不应触发重试。
			switch calls.Add(1) {
			case 1:
				w.WriteHeader(429)
				fmt.Fprint(w, `{"error":{"message":"busy"}}`)
				return
			case 2:
				if req["model"] != "small" {
					t.Error(req)
				}
			case 3:
				if req["model"] != "large" {
					t.Error(req)
				}
			default:
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":{"message":"bad input"}}`)
				return
			}
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"答复"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
		case "/v1/embeddings":
			if req["dimensions"] != float64(2) || req["model"] != "emb" {
				t.Error(req)
			}
			fmt.Fprint(w, `{"data":[{"object":"embedding","index":0,"embedding":[0.1,0.25]}]}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := &Config{APIKey: "test", BaseURL: srv.URL + "/v1", SmallModel: "small", LargeModel: "large", EmbeddingModel: "emb", EmbeddingDim: 2}
	ctx := context.Background()
	chat, embed, err := Models(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	msgs := []model.Message{{Role: "user", Content: "问"}}
	for _, task := range []string{"intent", "diagnose"} {
		text, n, err := chat(ctx, task, msgs, 0.2)
		if err != nil || text != "答复" || n != 7 {
			t.Fatalf("chat %s: %q, %d, %v", task, text, n, err)
		}
	}
	if _, _, err = chat(ctx, "intent", msgs, 0); err == nil || calls.Load() != 4 {
		t.Error("400 must not retry")
	}
	v, err := embed(ctx, []string{"test"})
	if err != nil || len(v) != 1 || v[0][1] != 0.25 {
		t.Error(err, v)
	}
}

// TestMySQLDateTimePrecision 验证自定义 DSN 仍按 UTC 保留微秒，同时保留其他连接选项。
func TestMySQLDateTimePrecision(t *testing.T) {
	for _, loc := range []string{"Local", "Asia%2FShanghai"} {
		values := map[string]string{"MYSQL_DSN": "user@tcp(m:3306)/example?loc=" + loc + "&timeTruncate=1s&parseTime=false&timeout=3s&interpolateParams=true"}
		c, err := parse(func(k string) string { return values[k] })
		if err != nil {
			t.Fatal(err)
		}
		db, err := mysql.ParseDSN(c.MySQLDSN)
		if err != nil {
			t.Fatal(err)
		}
		if db.Loc != time.UTC || !db.ParseTime || strings.Contains(c.MySQLDSN, "timeTruncate=") {
			t.Errorf("loc=%s did not normalize to UTC with full precision", loc)
		}
		if db.Timeout != 3*time.Second || !db.InterpolateParams || db.DBName != "example" {
			t.Error("unrelated MySQL options changed")
		}
	}
}
