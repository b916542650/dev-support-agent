// Package bootstrap 负责应用依赖的初始化、组装与释放。
package bootstrap

import (
	"database/sql"
	"time"

	"dev-support-agent/internal/config"

	_ "github.com/go-sql-driver/mysql"
)

// OpenDB 创建 MySQL 连接池，调用方负责关闭。
func OpenDB(cfg *config.Config) (*sql.DB, error) {
	// sql.Open 创建连接池，实际访问数据库时才建立连接。
	db, err := sql.Open("mysql", cfg.MySQLDSN)
	if err != nil {
		return nil, err
	}

	db.SetMaxOpenConns(30)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(5 * time.Minute)
	return db, nil
}
