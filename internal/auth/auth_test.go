package auth

import (
	"strings"
	"testing"

	"dev-support-agent/internal/config"
)

// TestPythonCompatibility 验证 Python 签发的 JWT 可用，并覆盖篡改、过期和算法不匹配的情况。
func TestPythonCompatibility(t *testing.T) {
	cfg := &config.Config{JWTAlgorithm: "HS256", JWTSecret: "not-a-live-test-secret-abcdef1234", JWTExpireMinutes: 720}
	// 用 python-jose 和测试密钥签发，刻意保留旧角色和旧租户。
	const token = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1MSIsInJvbGUiOiJhZG1pbiIsInRlbmFudF9pZCI6InQwIiwiZXhwIjo0MTAyNDQ0ODAwfQ.7dQ2FhC74b1kvc3-DNnPusVxz0gUCUrut4hL0XgIFtc"
	if id, err := Subject(cfg, token); err != nil || id != "u1" {
		t.Fatal(id, err)
	}
	if _, err := Subject(cfg, token+"a"); err == nil {
		t.Fatal("accepted tampered token")
	}
	user := User{ID: "u1", Role: "customer_dev", TenantID: "t1"}
	for _, minutes := range []int{720, -3} {
		cfg.JWTExpireMinutes = minutes
		signed, err := Sign(cfg, user)
		if err != nil {
			t.Fatal(err)
		}
		id, err := Subject(cfg, signed)
		if (minutes > 0 && (err != nil || id != "u1")) || (minutes < 0 && err == nil) {
			t.Fatal(id, err)
		}
	}
	cfg.JWTAlgorithm = "HS512"
	if _, err := Subject(cfg, token); err == nil {
		t.Fatal("accepted wrong algorithm")
	}
}

// TestPasswordTruncatesUTF8Bytes 验证第 72 字节落在汉字中间时仍能匹配 Python 生成的密码哈希。
func TestPasswordTruncatesUTF8Bytes(t *testing.T) {
	p := strings.Repeat("x", 71) + "你"
	// 测试哈希取自 Python 对密码编码后前 72 个字节的 bcrypt 运算。
	const hash = "$2b$04$oWCa2qWQNQeK.raVhERU1OqID/ACvRoimLTE/4m5SGnxPVuJ/olXq"
	if !VerifyPassword(p+"test", hash) || VerifyPassword("other", hash) || VerifyPassword("other", "malformed") {
		t.Fatal("bcrypt boundary or rejection mismatch")
	}
}
