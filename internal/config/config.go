// Package config 负责加载运行参数、兼容旧部署的连接配置，并创建模型客户端。
package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/joho/godotenv"
	"github.com/redis/go-redis/v9"
)

// Config 汇集服务和维护命令共用的设置。连接串和签名密钥可能包含敏感信息，不能整份写入日志。
type Config struct {
	// 对话与向量化共用兼容接口，重排使用独立地址。
	APIKey, BaseURL, SmallModel, LargeModel, EmbeddingModel, RerankModel, RerankURL string
	// 必须与 Milvus 集合中 embedding 字段的维度一致。
	EmbeddingDim int
	// 连接参数在加载时统一格式，存储层直接使用各自驱动需要的地址。
	MySQLDSN, RedisURL, MilvusAddr, MilvusCollection string
	// 迁移期间沿用原签名配置，令牌中的用户身份仍需到数据库核实。
	JWTSecret, JWTAlgorithm string
	JWTExpireMinutes        int // 新令牌的有效分钟数，已签发的令牌按自身过期时间校验
	// 依次控制意图追问、重排命中、向量命中和语义缓存复用。
	// 文档检索需要非空的重排结果，向量或重排分数任一达标即可命中。
	IntentConfidenceThreshold, RAGScoreThreshold, RAGVecHitThreshold, SemanticCacheSimThreshold float64
	// 单次工具调用的时限，每次重试重新计时。
	ToolTimeout time.Duration
	// 服务环境、日志级别、监听地址和知识文档根目录。
	AppEnv, LogLevel, Addr, KnowledgeDir string
}

// Load 优先保留进程环境变量，用工作目录下的 .env 补齐缺项。文件可以不存在，读取或解析失败则报错。
func Load() (*Config, error) {
	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		return nil, errors.New("cannot read .env, check syntax and permissions")
	}
	return parse(os.Getenv)
}

// parse 根据传入的取值函数解析配置，测试时可以独立验证每种部署方式。
func parse(get func(string) string) (*Config, error) {
	or := func(key, fallback string) string {
		if v := get(key); v != "" {
			return v
		}
		return fallback
	}
	// 同一服务的完整连接串与分项参数互斥，避免维护命令在配置冲突时误连其他库。
	// 报错只列出变量名，防止把密码一并输出。
	for _, keys := range [][]string{
		{"MYSQL_DSN", "MYSQL_HOST", "MYSQL_PORT", "MYSQL_USER", "MYSQL_PASSWORD", "MYSQL_DB"},
		{"REDIS_URL", "REDIS_ADDR", "REDIS_PASSWORD", "REDIS_DB"},
		{"MILVUS_URI", "MILVUS_ADDR"},
	} {
		if get(keys[0]) != "" {
			for _, k := range keys[1:] {
				if get(k) != "" {
					return nil, fmt.Errorf("conflicting settings: %s and %s", keys[0], k)
				}
			}
		}
	}
	// 保留原后端的模型分工，旧版单模型配置 LLM_MODEL 可作为大模型的备用值。
	c := &Config{
		APIKey: get("DASHSCOPE_API_KEY"), BaseURL: or("LLM_BASE_URL", "https://dashscope.aliyuncs.com/compatible-mode/v1"),
		SmallModel: or("LLM_MODEL_SMALL", "qwen-turbo"), LargeModel: or("LLM_MODEL_LARGE", or("LLM_MODEL", "qwen-plus")),
		EmbeddingModel: or("EMBEDDING_MODEL", "text-embedding-v3"), RerankModel: or("RERANK_MODEL", "gte-rerank-v2"),
		RerankURL:        or("RERANK_URL", "https://dashscope.aliyuncs.com/api/v1/services/rerank/text-rerank/text-rerank"),
		MilvusCollection: or("MILVUS_COLLECTION", "knowledge_chunk"), JWTSecret: get("JWT_SECRET"), JWTAlgorithm: or("JWT_ALGORITHM", "HS256"),
		AppEnv: or("APP_ENV", "dev"), LogLevel: or("LOG_LEVEL", "INFO"), Addr: or("HTTP_ADDR", ":8000"), KnowledgeDir: or("KNOWLEDGE_DIR", "data/knowledge"),
	}
	var err error
	c.EmbeddingDim, err = strconv.Atoi(or("EMBEDDING_DIM", "1024"))
	if err != nil || c.EmbeddingDim < 1 {
		return nil, errors.New("invalid EMBEDDING_DIM")
	}
	c.JWTExpireMinutes, err = strconv.Atoi(or("JWT_EXPIRE_MINUTES", "720"))
	if err != nil {
		return nil, errors.New("invalid JWT_EXPIRE_MINUTES")
	}
	// 超时按秒读取，允许小数。阈值和超时都必须是有限数值。
	timeout := 3.0
	for _, f := range []struct {
		key, def string
		value    *float64
	}{
		{"INTENT_CONFIDENCE_THRESHOLD", "0.6", &c.IntentConfidenceThreshold}, {"RAG_SCORE_THRESHOLD", "0.3", &c.RAGScoreThreshold},
		{"RAG_VEC_HIT_THRESHOLD", "0.45", &c.RAGVecHitThreshold}, {"SEMANTIC_CACHE_SIM_THRESHOLD", "0.95", &c.SemanticCacheSimThreshold},
		{"TOOL_TIMEOUT_SECONDS", "3", &timeout},
	} {
		*f.value, err = strconv.ParseFloat(or(f.key, f.def), 64)
		if err != nil || math.IsNaN(*f.value) || math.IsInf(*f.value, 0) {
			return nil, fmt.Errorf("invalid %s", f.key)
		}
	}
	c.ToolTimeout = time.Duration(timeout * float64(time.Second))
	if c.ToolTimeout <= 0 {
		return nil, errors.New("invalid TOOL_TIMEOUT_SECONDS")
	}
	// 使用驱动解析或拼装 DSN，保留连接选项和密码中的特殊字符。
	db := mysql.NewConfig()
	if dsn := get("MYSQL_DSN"); dsn != "" {
		db, err = mysql.ParseDSN(dsn)
		if err != nil || db.DBName == "" {
			return nil, errors.New("invalid MYSQL_DSN or missing database")
		}
	} else {
		port, err := strconv.ParseUint(or("MYSQL_PORT", "3307"), 10, 16)
		if err != nil || port == 0 {
			return nil, errors.New("invalid MYSQL_PORT")
		}
		db.Net = "tcp"
		db.Addr = net.JoinHostPort(or("MYSQL_HOST", "127.0.0.1"), strconv.Itoa(int(port)))
		db.User = or("MYSQL_USER", "devsupport")
		db.Passwd = get("MYSQL_PASSWORD")
		db.DBName = or("MYSQL_DB", "devsupport")
		db.Params = map[string]string{"charset": "utf8mb4"}
	}
	db.ParseTime = true
	// 旧消息的 DATETIME(6) 按 UTC 存储。覆盖 DSN 中的时区和截断选项，保留同一秒内的消息顺序。
	db.Loc = time.UTC
	if err := db.Apply(mysql.TimeTruncate(0)); err != nil {
		return nil, errors.New("invalid MySQL time settings")
	}
	c.MySQLDSN = db.FormatDSN()
	// 分项配置通过 URL 编码密码，避免其中的特殊字符被误读为地址分隔符。
	c.RedisURL = get("REDIS_URL")
	if c.RedisURL == "" {
		u := url.URL{Scheme: "redis", Host: or("REDIS_ADDR", "localhost:6380"), Path: "/" + or("REDIS_DB", "0")}
		if p := get("REDIS_PASSWORD"); p != "" {
			u.User = url.UserPassword("", p)
		}
		c.RedisURL = u.String()
	}
	if _, err := redis.ParseURL(c.RedisURL); err != nil {
		return nil, errors.New("invalid Redis address or DB")
	}
	// 旧部署传入 HTTP 地址，Go 客户端使用主机和端口。拒绝无法转交给客户端的认证信息和路径。
	addr := or("MILVUS_URI", or("MILVUS_ADDR", "localhost:19531"))
	if strings.Contains(addr, "://") {
		u, err := url.Parse(addr)
		if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || strings.Trim(u.Path, "/") != "" {
			return nil, errors.New("expected MILVUS_URI=http://host:port")
		}
		addr = u.Host
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return nil, errors.New("invalid Milvus host:port")
	}
	c.MilvusAddr = addr
	return c, nil
}
