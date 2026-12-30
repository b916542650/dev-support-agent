package memory

// demoPlans 依次记录套餐编号、名称、每秒请求上限、月配额、配额内单价和超额单价。
var demoPlans = [][]any{
	{"plan_free", "免费版", 5, 10000, 0.01, 0.02},
	{"plan_basic", "基础版", 20, 100000, 0.008, 0.015},
	{"plan_pro", "专业版", 50, 500000, 0.006, 0.012},
	{"plan_enterprise", "企业版", 200, 2000000, 0.004, 0.008},
}

// demoTenants 将租户编号和名称关联到套餐，平台内部租户没有客户套餐。
var demoTenants = [][]any{
	{"t_acme", "Acme 数据科技", "plan_pro"},
	{"t_globex", "Globex 金融", "plan_enterprise"},
	{"t_initech", "Initech 物流", "plan_basic"},
	{"t_platform", "DevSupport 平台（内部）", nil},
}

// demoAccounts 依次记录用户编号、租户、登录名、角色和显示名称。密码哈希在写入时生成。
var demoAccounts = [][]any{
	{"u_acme_dev", "t_acme", "dev_acme", "customer_dev", "Acme 开发者"},
	{"u_acme_admin", "t_acme", "admin_acme", "customer_admin", "Acme 管理员"},
	{"u_globex_dev", "t_globex", "dev_globex", "customer_dev", "Globex 开发者"},
	{"u_globex_admin", "t_globex", "admin_globex", "customer_admin", "Globex 管理员"},
	{"u_initech_dev", "t_initech", "dev_initech", "customer_dev", "Initech 开发者"},
	{"u_support1", "t_platform", "support1", "support", "技术支持-小王"},
	{"u_support2", "t_platform", "support2", "support", "技术支持-小李"},
	{"u_admin", "t_platform", "admin", "admin", "系统管理员"},
}

// demoApps 将每个演示应用关联到所属租户，供日志和密钥查询核对归属。
var demoApps = [][]any{
	{"app_acme", "t_acme", "Acme 生产应用"},
	{"app_globex", "t_globex", "Globex 风控应用"},
	{"app_initech", "t_initech", "Initech 物流应用"},
}

// demoKeys 按密钥编号、应用、租户、脱敏值、状态和到期时间排列，覆盖到期及有效场景。
var demoKeys = [][]any{
	{"key_acme_expired", "app_acme", "t_acme", "ak_live_****8a2f", "EXPIRED", "2026-06-10 00:00:00"},
	{"key_acme_active", "app_acme", "t_acme", "ak_live_****3c7d", "ACTIVE", "2027-01-01 00:00:00"},
	{"key_globex_active", "app_globex", "t_globex", "ak_live_****b19e", "ACTIVE", "2027-01-01 00:00:00"},
	{"key_initech_active", "app_initech", "t_initech", "ak_live_****6d40", "ACTIVE", "2027-01-01 00:00:00"},
}

// demoEndpoints 将接口编号、产品、请求路径和展示名称对应起来。
var demoEndpoints = [][]any{
	{"ep_idcard", "实名认证", "/v1/idcard/verify", "身份证实名核验"},
	{"ep_company", "数据查询", "/v1/company/query", "企业信息查询"},
	{"ep_risk", "风控评分", "/v1/risk/score", "风控评分"},
	{"ep_bankcard", "实名认证", "/v1/bankcard/verify", "银行卡核验"},
}

// demoErrors 保存错误码、名称、HTTP 状态、原因和处理步骤，供已知错误码直接查询。
var demoErrors = [][]any{
	{"AUTH_KEY_EXPIRED", "API Key 已过期", 401, "请求使用的 API Key 已超过有效期。", "1. 登录控制台查看 Key 状态与过期时间；2. 重新生成 API Key；3. 更新服务端配置后重试。"},
	{"AUTH_KEY_INVALID", "API Key 无效", 401, "API Key 不存在、被禁用或格式错误。", "1. 核对 Key 是否复制完整；2. 确认 Key 未被禁用；3. 使用控制台有效 Key 重试。"},
	{"SIGN_INVALID", "签名错误", 401, "请求签名与服务端计算不一致，常见于参数排序、时间戳或密钥错误。", "1. 按文档对参数字典序排序拼接；2. 确认使用正确 Secret；3. 校验时间戳在 5 分钟内；4. 重新计算签名。"},
	{"PERMISSION_DENIED", "权限不足", 403, "当前应用无该接口或资源的访问权限。", "1. 确认应用已开通该 API 产品；2. 联系管理员授权；3. 重试。"},
	{"PRODUCT_NOT_ENABLED", "接口未开通", 403, "该 API 产品尚未为应用开通。", "1. 控制台开通对应 API 产品；2. 等待生效后重试。"},
	{"IP_NOT_ALLOWED", "IP 不在白名单", 403, "请求来源 IP 不在应用配置的白名单内。", "1. 控制台将服务器出口 IP 加入白名单；2. 等待生效后重试。"},
	{"NOT_FOUND", "接口不存在", 404, "请求路径错误或接口已下线。", "1. 核对接口路径与版本；2. 参考最新文档。"},
	{"REQUEST_TIMEOUT", "请求超时", 408, "请求处理超时，可能为网络或上游慢。", "1. 增大客户端超时时间；2. 重试；3. 持续出现请提工单。"},
	{"RATE_LIMIT_EXCEEDED", "QPS 超限", 429, "单位时间请求数超过套餐 QPS 限制。", "1. 客户端做本地限速；2. 采用指数退避重试；3. 错峰调用；4. 如需更高并发请升级套餐。"},
	{"QUOTA_EXCEEDED", "调用量超额", 429, "本月调用量已超出套餐配额。", "1. 查看本月用量；2. 升级套餐或购买加量包；3. 次月自动恢复。"},
	{"INTERNAL_ERROR", "服务端错误", 500, "服务端内部异常。", "1. 稍后重试；2. 记录 request_id；3. 持续出现请提工单。"},
	{"PARAM_MISSING", "参数缺失", 400, "缺少必填参数。", "1. 对照文档补齐必填参数；2. 重试。"},
	{"PARAM_INVALID", "参数格式错误", 400, "参数类型或格式不符合要求。", "1. 核对参数类型与格式；2. 修正后重试。"},
	{"BALANCE_NOT_ENOUGH", "余额不足", 402, "账户余额不足以完成本次计费调用。", "1. 控制台充值；2. 充值后重试。"},
	{"DATA_EMPTY", "查询结果为空", 200, "请求成功但未命中数据，可能为参数不匹配或数据未覆盖。", "1. 核对查询参数；2. 确认数据覆盖范围；3. 如确认应有数据请提数据质量工单。"},
	{"DATA_INCONSISTENT", "数据不一致", 200, "返回数据与预期来源存在差异，可能为更新延迟。", "1. 查看数据更新时间；2. 提供对比样例提数据质量工单。"},
	{"WEBHOOK_DELIVERY_FAILED", "回调投递失败", 200, "平台已发送回调但客户地址返回非 2xx 或不可达。", "1. 确认回调地址可公网访问；2. 返回 200 表示已接收；3. 平台会按策略重试。"},
	{"WEBHOOK_SIGN_INVALID", "回调验签失败", 200, "客户侧对回调验签失败。", "1. 使用回调密钥按文档验签；2. 注意原始 body 不要被改写。"},
}

// demoUsage 按租户和月份记录总调用次数与超额次数，供账单对比使用。
var demoUsage = [][]any{
	{"t_acme", "2026-04", 210000, 0},
	{"t_acme", "2026-05", 215000, 0},
	{"t_acme", "2026-06", 560000, 60000},
	{"t_globex", "2026-05", 1500000, 0},
	{"t_globex", "2026-06", 1620000, 0},
	{"t_initech", "2026-05", 60000, 0},
	{"t_initech", "2026-06", 72000, 0},
}

// demoInvoices 依次保存账单编号、租户、月份、费用明细、总金额和出账状态。
var demoInvoices = [][]any{
	{"inv_t_acme_202604", "t_acme", "2026-04", "{\"plan\": \"专业版\", \"base_calls\": 210000, \"base_fee\": 1260.0, \"overage_calls\": 0, \"overage_fee\": 0.0, \"total\": 1260.0}", 1260.0, "ISSUED"},
	{"inv_t_acme_202605", "t_acme", "2026-05", "{\"plan\": \"专业版\", \"base_calls\": 215000, \"base_fee\": 1290.0, \"overage_calls\": 0, \"overage_fee\": 0.0, \"total\": 1290.0}", 1290.0, "ISSUED"},
	{"inv_t_acme_202606", "t_acme", "2026-06", "{\"plan\": \"专业版\", \"base_calls\": 500000, \"base_fee\": 3000.0, \"overage_calls\": 60000, \"overage_fee\": 720.0, \"total\": 3720.0}", 3720.0, "ISSUED"},
	{"inv_t_globex_202605", "t_globex", "2026-05", "{\"plan\": \"企业版\", \"base_calls\": 1500000, \"base_fee\": 6000.0, \"overage_calls\": 0, \"overage_fee\": 0.0, \"total\": 6000.0}", 6000.0, "ISSUED"},
	{"inv_t_globex_202606", "t_globex", "2026-06", "{\"plan\": \"企业版\", \"base_calls\": 1620000, \"base_fee\": 6480.0, \"overage_calls\": 0, \"overage_fee\": 0.0, \"total\": 6480.0}", 6480.0, "ISSUED"},
	{"inv_t_initech_202605", "t_initech", "2026-05", "{\"plan\": \"基础版\", \"base_calls\": 60000, \"base_fee\": 480.0, \"overage_calls\": 0, \"overage_fee\": 0.0, \"total\": 480.0}", 480.0, "ISSUED"},
	{"inv_t_initech_202606", "t_initech", "2026-06", "{\"plan\": \"基础版\", \"base_calls\": 72000, \"base_fee\": 576.0, \"overage_calls\": 0, \"overage_fee\": 0.0, \"total\": 576.0}", 576.0, "ISSUED"},
}
