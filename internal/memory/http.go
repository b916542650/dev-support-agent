package memory

import (
	"context"
	"database/sql"
	"time"

	"dev-support-agent/internal/auth"
)

// HTTPStore 使用应用提供的数据库连接池，封装 HTTP 接口所需的查询与事务。
type HTTPStore struct{ DB *sql.DB }

// userSelect 列出登录和鉴权共用的用户资料字段。
const userSelect = "SELECT u.id,u.username,u.display_name,u.role,u.tenant_id,t.name"

// userJoin 通过左连接保留缺少租户名称的用户记录。
const userJoin = " FROM user u LEFT JOIN tenant t ON t.id=u.tenant_id"

// CurrentUser 按令牌中的用户标识读取最新角色和租户信息。
func (s HTTPStore) CurrentUser(ctx context.Context, id string) (auth.User, error) {
	var u auth.User
	err := s.DB.QueryRowContext(ctx, userSelect+userJoin+" WHERE u.id=?", id).Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.TenantID, &u.TenantName)
	return u, err
}

// LoginUser 按用户名查询用户资料和登录校验所需的密码哈希。
func (s HTTPStore) LoginUser(ctx context.Context, name string) (auth.User, string, error) {
	var u auth.User
	var hash string
	err := s.DB.QueryRowContext(ctx, userSelect+",u.password_hash"+userJoin+" WHERE u.username=?", name).Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.TenantID, &u.TenantName, &hash)
	return u, hash, err
}

// write 在同一事务内执行写操作，仅在回调成功后提交。
func (s HTTPStore) write(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// 回调出错或异常退出时回滚，提交成功后再次回滚不会改变结果。
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// httpRows 逐行转换查询结果并检查迭代错误，空结果返回可编码为空数组的切片。
func httpRows[T any](ctx context.Context, db *sql.DB, query string, args []any, read func(*sql.Rows) (T, error)) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]T, 0)
	for rows.Next() {
		item, err := read(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// isoDate 按原接口格式输出时间，仅在微秒部分非零时保留六位小数。
func isoDate(t time.Time) string {
	if t.Nanosecond()/1000 == 0 {
		return t.Format("2006-01-02T15:04:05")
	}
	return t.Format("2006-01-02T15:04:05.000000")
}

// httpObject 表示直接用于 HTTP 响应或消息元数据的键值对象。
type httpObject = map[string]any

// audit 在业务事务内写入审计日志，使操作和记录一同提交或回滚。
func audit(ctx context.Context, tx *sql.Tx, tenant, user, action, detail string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO audit_log (tenant_id,user_id,action,detail,created_at) VALUES (?,?,?,?,?)", tenant, user, action, detail, time.Now().UTC())
	return err
}
