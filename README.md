# DevSupport Agent

DevSupport AI 后端，默认监听 8000 端口。保留原前端使用的 HTTP、SSE、Bearer JWT、MySQL、Redis 和 Milvus 数据格式

## 接入已有部署

在项目根目录执行命令。使用 Go 1.26.11，依赖锁定在 `go.mod` 和 `go.sum`。

1. 通过进程环境或根目录的 `.env` 提供原后端配置。进程环境优先。沿用原来的 `MYSQL_*`、`REDIS_URL`、`MILVUS_URI`、`MILVUS_COLLECTION`、`JWT_*` 和模型配置。显式提供原来的 `MYSQL_PASSWORD` 和 `JWT_SECRET`，代码中没有内置演示密码作为数据库密码或 JWT 密钥。签名密钥或算法改变后，旧令牌会失效。
2. 保留旧向量模型和维度。默认使用 `text-embedding-v3`、1024 维和集合 `knowledge_chunk`。模型调用使用 `DASHSCOPE_API_KEY`。缺少密钥时仍可登录、浏览文档和查询历史，AI 请求可能触发故障转人工及建单。
3. 停止向旧后端派发新请求，等待在途请求完成。启动 Go 服务后，原前端可继续将 `/api` 代理到 `http://localhost:8000`。

```sh
go build -o dev-support-agent ./cmd
./dev-support-agent web
```

在另一终端执行 `curl -fsS http://localhost:8000/api/health`。预期返回 `status=ok`、环境名和版本。健康接口只报告服务状态，另用原账号和旧令牌核对 `/api/auth/me`、已有会话和工单。Swagger 在 `/docs`，ReDoc 在 `/redoc`，接口定义在 `/openapi.json`。客户知识文档接口为 `/api/docs`。

### 配置对照

| 服务 | 未设置地址时的原项目默认值 | 独立本地环境的 .env.example |
| --- | --- | --- |
| MySQL | 127.0.0.1:3307 | 127.0.0.1:13307 |
| Redis | redis://localhost:6380/0 | redis://127.0.0.1:16380/0 |
| Milvus | http://localhost:19531 | http://127.0.0.1:19532 |
| HTTP | :8000 | :8000 |

也可使用参考 Go 工程的 `MYSQL_DSN`、`REDIS_ADDR` 加 `REDIS_PASSWORD`、`REDIS_DB`，或 `MILVUS_ADDR`。同一服务只设置一套地址格式。MySQL DSN 需含库名。驱动统一启用 parseTime，使用 UTC 读写，禁用时间截断，以保留消息的微秒顺序。Milvus 连接使用 HTTP URI 或 host:port。服务支持 HS256、HS384、HS512，默认 HS256 和 720 分钟。旧令牌以当前时间校验，权限按数据库中的当前角色和租户判定。

## 从零启动独立开发环境

仅在新环境使用本节。先确认没有导出指向旧库的环境变量。使用支持内联 configs.content 的 Docker Compose。MySQL 8.0、Redis 7.2 和 Milvus 2.4.13 的端口只绑定本机，数据卷按 Compose 项目隔离。Milvus 使用内嵌 etcd 和本地持久卷，不依赖单独的 MinIO 镜像。

```sh
cp -n .env.example .env
```

在 `.env` 填入新环境的 `MYSQL_PASSWORD`、`JWT_SECRET` 和自己的 `DASHSCOPE_API_KEY`。可分别用 `openssl rand -hex 32` 生成前两项。首次建表和写入演示数据不调用模型。下列步骤中的知识导入会调用向量服务。

```sh
docker compose up -d --wait
go run ./cmd init-db
go run ./cmd seed-data
go run ./cmd load-data
go run ./cmd web
```

演示客户有 `dev_acme`、`admin_acme`，客服为 `support1`，管理员为 `admin`。演示密码均为 `password123`，只用于测试。可用“实名认证接口返回 401，request_id 是 req_20260615_8842”验证调用日志、密钥状态和错误码引用。结束后执行 `docker compose down` 保留数据卷。

## 维护命令及数据影响

| 命令 | 对当前配置所指存储的影响 |
| --- | --- |
| `go run ./cmd init-db` | 读取根目录的 init.sql，补建 19 张表及 Milvus 集合。不会自动修改已有列。加 `--recreate` 会删除原表及集合后重建。 |
| `go run ./cmd seed-data` | 在事务中清理并重写套餐、租户、用户、应用、密钥、接口、错误码、调用日志、用量、账单 10 张表。密码重新用 bcrypt 加盐。内置原脚本确定性生成的 1,261 条日志，保留原请求号、时间和统计。 |
| `go run ./cmd load-data` | 读取 8 篇 Markdown，预检登记表、字段长度、向量和维度后重建当前集合，登记文档。重建和 MySQL 登记无法跨库原子提交，执行前备份。完成后重启 Web 服务以刷新进程内 BM25 索引。 |
| `go run ./cmd eval` | 与 `POST /api/eval/run` 共用 15 条业务样例、8 条脱敏样例和 6 项指标。删除全部 `routecache:*` 及样例租户的语义缓存，保留已有会话记忆。 |
| `go run ./cmd benchmark` | 只先删除 `semcache:t_acme`，以 4 并发运行冷、热两轮，每轮 6 个问题各 2 次。输出吞吐、延迟、命中数、冷启动阶段耗时和 P95 变化。 |

**评估和压测均会调用真实编排器。** 与在线服务共用 MySQL 和 Redis，会写入历史、链路、工具调用和用量，可能产生模型费用及业务工单。重复执行沿用固定会话编号。请先核对目标库。

## 工程组织和兼容边界

- `cmd/main.go` 处理进程信号和退出状态，`cmd/root.go` 用 Cobra 注册各子命令，执行 `go run ./cmd --help` 查看用法。
- `internal/bootstrap` 创建 MySQL 连接池，组装并释放 Web、评估和压测共用的服务依赖。
- `internal/config` 加载配置并创建 Eino 模型客户端，`internal/model` 定义共享数据类型。
- `internal/handler` 与 `internal/auth` 提供 23 条显式路由和 4 个 FastAPI 文档路径。文档页面及 OpenAPI 来自原应用快照。修改接口后需同步更新快照和契约测试。
- `internal/graph` 使用 Eino compose.Graph 编排七类意图，`internal/agent` 负责诊断、计费、文档、建单和审查，`internal/skill` 处理多轮上下文，`internal/mcp` 提供 8 个普通工具及 3 个受限操作。
- `internal/memory` 负责 SQL、会话和缓存。历史最多 20 条，历史和实体分别保留 6 小时，首轮路由保留 24 小时，语义缓存每租户最多 200 条。API Key 过期判断仍用 2026-06-15 零时，两条建单路径仍生成 `tk_20260615_` 加 6 位随机十六进制字符的编号。
- `internal/loader` 与 `internal/rag` 负责切片和混合检索。原集合使用 INT64 自增主键 pk 与向量列 embedding，直接用参考项目的 Milvus Go SDK 处理向量和空结果回退。gse 使用内置简体词典和 HMM，同时服务于 BM25 建索引及查询。向量、BM25 各取最多 20 条，按正文去重后用 RRF 融合，再由 `internal/rag/rerank` 调用 DashScope 重排。
- `data/knowledge` 的原文可直接维护。文档中心下次请求即读取新内容，修改检索语料需重新导入。发布二进制时一并携带此目录，需要初始化时也携带 init.sql。默认路径相对工作目录。

## 回归和验收记录

```sh
go mod verify
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
```

默认测试不需要外部服务。以下环境变量只用于一次性测试副本，设置后重新执行上述测试。不要指向业务环境。

| 测试变量 | 要求 |
| --- | --- |
| `DEVSUPPORT_EMPTY_MYSQL_DSN` | 单独的空 MySQL 库，测试会建表和灌入数据。再次测试需要另一个空库。 |
| `DEVSUPPORT_TEST_MYSQL_DSN`、`DEVSUPPORT_HTTP_TEST_DSN` | 已写入演示数据的隔离 MySQL 库，DSN 需带 `parseTime=true`。用于图、工具及 HTTP 集成。 |
| `DEVSUPPORT_TEST_REDIS_URL` | 隔离 Redis 库，供会话、路由和语义缓存测试读写。 |
| `DEVSUPPORT_EMPTY_EVAL_REDIS_URL` | 独立空 Redis 库，专门验证评估清理范围。 |
| `TEST_MILVUS_ADDR` | 隔离 Milvus 的 host:port。集成测试创建并清理单独的临时集合。 |
