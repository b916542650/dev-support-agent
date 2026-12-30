CREATE TABLE IF NOT EXISTS agent_trace (
	-- 每行对应一次对话中的一个处理阶段，按 trace_id 分组，按 step_order 还原编排顺序。
	id BIGINT NOT NULL AUTO_INCREMENT,
	trace_id VARCHAR(64) NOT NULL,
	conversation_id VARCHAR(64),
	message_id VARCHAR(64),
	tenant_id VARCHAR(64) NOT NULL,
	agent_name VARCHAR(64) NOT NULL,
	step_order INTEGER NOT NULL,
	input_summary TEXT NOT NULL,
	output_summary TEXT NOT NULL,
	status VARCHAR(16) NOT NULL,
	duration_ms INTEGER NOT NULL,
	token_usage INTEGER NOT NULL,
	hit_docs JSON NOT NULL,
	error_message TEXT,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	KEY `ix_agent_trace_conversation_id` (`conversation_id`),
	KEY `ix_agent_trace_tenant_id` (`tenant_id`),
	KEY `ix_agent_trace_trace_id` (`trace_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS api_call_log (
	-- 记录客户调用平台接口的结果。诊断时按请求编号定位，限流统计按租户、接口和时间窗口聚合。
	request_id VARCHAR(64) NOT NULL,
	tenant_id VARCHAR(64) NOT NULL,
	app_id VARCHAR(64) NOT NULL,
	api_key_id VARCHAR(64),
	endpoint VARCHAR(128) NOT NULL,
	http_status INTEGER NOT NULL,
	error_code VARCHAR(64),
	latency_ms INTEGER NOT NULL,
	client_ip VARCHAR(64),
	created_at DATETIME NOT NULL,
	PRIMARY KEY (request_id),
	KEY `ix_api_call_log_app_id` (`app_id`),
	KEY `ix_api_call_log_created_at` (`created_at`),
	KEY `ix_api_call_log_endpoint` (`endpoint`),
	KEY `ix_api_call_log_error_code` (`error_code`),
	KEY `ix_api_call_log_http_status` (`http_status`),
	KEY `ix_api_call_log_tenant_id` (`tenant_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS api_endpoint (
	-- 接口目录将请求路径关联到产品和接口名称，供演示数据和故障排查使用。
	id VARCHAR(64) NOT NULL,
	product VARCHAR(64) NOT NULL,
	path VARCHAR(128) NOT NULL,
	name VARCHAR(128) NOT NULL,
	PRIMARY KEY (id),
	KEY `ix_api_endpoint_path` (`path`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS audit_log (
	-- 保存客服接管、人工回复和工单变更的操作人及明细，随对应业务变更一起提交。
	id BIGINT NOT NULL AUTO_INCREMENT,
	tenant_id VARCHAR(64),
	user_id VARCHAR(64),
	action VARCHAR(64) NOT NULL,
	detail TEXT NOT NULL,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	KEY `ix_audit_log_tenant_id` (`tenant_id`),
	KEY `ix_audit_log_user_id` (`user_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS conversation (
	-- 会话归属由租户和发起用户确定。是否转人工由专用字段控制，不能仅凭存在工单判断。
	id VARCHAR(64) NOT NULL,
	tenant_id VARCHAR(64) NOT NULL,
	user_id VARCHAR(64) NOT NULL,
	channel VARCHAR(32) NOT NULL,
	status VARCHAR(16) NOT NULL,
	latest_intent VARCHAR(64),
	collected_entities JSON NOT NULL,
	resolved_by_ai BOOL NOT NULL,
	transferred_to_human BOOL NOT NULL,
	satisfaction VARCHAR(16),
	created_at DATETIME NOT NULL,
	updated_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	KEY `ix_conversation_tenant_id` (`tenant_id`),
	KEY `ix_conversation_user_id` (`user_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS error_code (
	-- 已知错误码的原因和处理步骤可直接作为诊断证据，避免重复检索知识库。
	code VARCHAR(64) NOT NULL,
	name VARCHAR(128) NOT NULL,
	http_status INTEGER NOT NULL,
	cause TEXT NOT NULL,
	fix_steps TEXT NOT NULL,
	PRIMARY KEY (code)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS feedback (
	-- 按会话记录客户评价或转人工请求，针对具体回复时另存消息编号。
	id BIGINT NOT NULL AUTO_INCREMENT,
	conversation_id VARCHAR(64) NOT NULL,
	message_id VARCHAR(64),
	tenant_id VARCHAR(64) NOT NULL,
	type VARCHAR(16) NOT NULL,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	KEY `ix_feedback_conversation_id` (`conversation_id`),
	KEY `ix_feedback_tenant_id` (`tenant_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS invoice (
	-- 租户月账单保留计费明细与总额，便于对照配额内费用和超额费用。
	id VARCHAR(64) NOT NULL,
	tenant_id VARCHAR(64) NOT NULL,
	month VARCHAR(7) NOT NULL,
	items JSON NOT NULL,
	amount DOUBLE NOT NULL,
	status VARCHAR(16) NOT NULL,
	PRIMARY KEY (id),
	KEY `ix_invoice_month` (`month`),
	KEY `ix_invoice_tenant_id` (`tenant_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS knowledge_document (
	-- 保存文档编号、相对路径、版本和切片数。正文由本地文件提供，向量和片段保存在 Milvus。
	id VARCHAR(64) NOT NULL,
	title VARCHAR(128) NOT NULL,
	category VARCHAR(64) NOT NULL,
	version VARCHAR(32) NOT NULL,
	status VARCHAR(16) NOT NULL,
	source_path VARCHAR(255) NOT NULL,
	chunk_count INTEGER NOT NULL,
	updated_at DATETIME NOT NULL,
	PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS plan (
	-- 套餐规定每秒请求上限、月度配额以及配额内和超额部分各自的单价。
	id VARCHAR(64) NOT NULL,
	name VARCHAR(64) NOT NULL,
	qps_limit INTEGER NOT NULL,
	monthly_quota INTEGER NOT NULL,
	price_per_call DOUBLE NOT NULL,
	overage_price_per_call DOUBLE NOT NULL,
	PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS ticket (
	-- 工单保存诊断证据、关联请求及处理状态，客服可通过会话编号回看上下文。
	ticket_id VARCHAR(64) NOT NULL,
	tenant_id VARCHAR(64) NOT NULL,
	user_id VARCHAR(64) NOT NULL,
	category VARCHAR(32) NOT NULL,
	priority VARCHAR(8) NOT NULL,
	status VARCHAR(24) NOT NULL,
	title VARCHAR(255) NOT NULL,
	summary TEXT NOT NULL,
	related_request_ids JSON NOT NULL,
	related_endpoint VARCHAR(128),
	error_code VARCHAR(64),
	evidence TEXT NOT NULL,
	ai_diagnosis TEXT NOT NULL,
	assignee VARCHAR(64),
	conversation_id VARCHAR(64),
	created_at DATETIME NOT NULL,
	updated_at DATETIME NOT NULL,
	PRIMARY KEY (ticket_id),
	KEY `ix_ticket_status` (`status`),
	KEY `ix_ticket_tenant_id` (`tenant_id`),
	KEY `ix_ticket_user_id` (`user_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS token_usage (
	-- 按租户和会话统计模型用量。多模型合并计量时只写入已知的总量。
	id BIGINT NOT NULL AUTO_INCREMENT,
	tenant_id VARCHAR(64) NOT NULL,
	conversation_id VARCHAR(64),
	model VARCHAR(64) NOT NULL,
	prompt_tokens INTEGER NOT NULL,
	completion_tokens INTEGER NOT NULL,
	total_tokens INTEGER NOT NULL,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	KEY `ix_token_usage_conversation_id` (`conversation_id`),
	KEY `ix_token_usage_tenant_id` (`tenant_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS tool_call_log (
	-- 记录工具调用的脱敏摘要和执行结果。建单成功时，该记录和工单在同一事务提交。
	id BIGINT NOT NULL AUTO_INCREMENT,
	trace_id VARCHAR(64) NOT NULL,
	tenant_id VARCHAR(64) NOT NULL,
	tool_name VARCHAR(64) NOT NULL,
	args_summary TEXT NOT NULL,
	result_summary TEXT NOT NULL,
	status VARCHAR(16) NOT NULL,
	duration_ms INTEGER NOT NULL,
	error_message TEXT,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	KEY `ix_tool_call_log_tenant_id` (`tenant_id`),
	KEY `ix_tool_call_log_trace_id` (`trace_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS usage_record (
	-- 按租户和月份记录总调用量及其中的超额部分，用于解释月度账单变化。
	id BIGINT NOT NULL AUTO_INCREMENT,
	tenant_id VARCHAR(64) NOT NULL,
	month VARCHAR(7) NOT NULL,
	call_count INTEGER NOT NULL,
	overage_count INTEGER NOT NULL,
	PRIMARY KEY (id),
	KEY `ix_usage_record_month` (`month`),
	KEY `ix_usage_record_tenant_id` (`tenant_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS message (
	-- 会话消息按微秒级 UTC 时间排序，meta 保留引用、诊断卡片、链路或人工回复信息。
	id VARCHAR(64) NOT NULL,
	conversation_id VARCHAR(64) NOT NULL,
	`role` VARCHAR(16) NOT NULL,
	content TEXT NOT NULL,
	meta JSON NOT NULL,
	created_at DATETIME(6) NOT NULL,
	PRIMARY KEY (id),
	FOREIGN KEY(conversation_id) REFERENCES conversation (id),
	KEY `ix_message_conversation_id` (`conversation_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS tenant (
	-- 租户是业务数据的隔离单位，内部平台租户可以不关联客户套餐。
	id VARCHAR(64) NOT NULL,
	name VARCHAR(128) NOT NULL,
	plan_id VARCHAR(64),
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	FOREIGN KEY(plan_id) REFERENCES plan (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS app (
	-- 一个租户可拥有多个应用，调用记录和密钥均可按应用定位。
	id VARCHAR(64) NOT NULL,
	tenant_id VARCHAR(64) NOT NULL,
	name VARCHAR(128) NOT NULL,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	FOREIGN KEY(tenant_id) REFERENCES tenant (id),
	KEY `ix_app_tenant_id` (`tenant_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS user (
	-- 账号归属和当前角色以本表为准，登录时使用原有 bcrypt 哈希校验密码。
	id VARCHAR(64) NOT NULL,
	tenant_id VARCHAR(64) NOT NULL,
	username VARCHAR(64) NOT NULL,
	password_hash VARCHAR(255) NOT NULL,
	`role` VARCHAR(32) NOT NULL,
	display_name VARCHAR(64) NOT NULL,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	FOREIGN KEY(tenant_id) REFERENCES tenant (id),
	KEY `ix_user_tenant_id` (`tenant_id`),
	UNIQUE KEY `ix_user_username` (`username`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS api_key (
	-- 存储密钥的脱敏展示值、状态和到期时间，诊断时结合应用及租户归属查询。
	id VARCHAR(64) NOT NULL,
	app_id VARCHAR(64) NOT NULL,
	tenant_id VARCHAR(64) NOT NULL,
	key_masked VARCHAR(64) NOT NULL,
	status VARCHAR(16) NOT NULL,
	expire_at DATETIME,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	FOREIGN KEY(app_id) REFERENCES app (id),
	KEY `ix_api_key_app_id` (`app_id`),
	KEY `ix_api_key_tenant_id` (`tenant_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
