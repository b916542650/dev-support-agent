// Package auth 校验登录密码和 JWT，并根据用户当前的角色与租户判断访问权限。
package auth

import (
	"errors"
	"time"

	"dev-support-agent/internal/config"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

// User 保存从数据库读取的用户身份和所属租户信息。
type User struct {
	ID          string  `json:"user_id"`      // 对应 JWT 的 sub 声明
	Username    string  `json:"username"`     // 登录时用于查询账号的用户名
	DisplayName string  `json:"display_name"` // 面向用户展示的名称
	Role        string  `json:"role"`         // 鉴权时以数据库中的当前角色为准
	TenantID    string  `json:"tenant_id"`    // 判断是否有权访问目标租户数据的依据
	TenantName  *string `json:"tenant_name"`  // 关联租户不存在时为 nil
}

// Internal 判断用户是否为技术支持人员或平台管理员。
func (u User) Internal() bool { return u.Role == "support" || u.Role == "admin" }

// CanAccess 允许内部人员跨租户访问，其他用户仅可访问所属租户。
func (u User) CanAccess(tenant string) bool { return u.Internal() || u.TenantID == tenant }

// VerifyPassword 按原服务的字节截断规则校验 bcrypt 密码哈希。
func VerifyPassword(plain, hash string) bool {
	// 沿用 Python 服务的 72 字节上限，即使边界落在多字节字符中间也按字节截断。
	if len(plain) > 72 {
		plain = plain[:72]
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}

// Sign 使用配置的 HMAC 算法签发包含用户身份和过期时间的 JWT。
func Sign(cfg *config.Config, u User) (string, error) {
	method, ok := jwt.GetSigningMethod(cfg.JWTAlgorithm).(*jwt.SigningMethodHMAC)
	if !ok || cfg.JWTSecret == "" {
		return "", errors.New("missing or invalid JWT signing configuration")
	}
	claims := jwt.MapClaims{"sub": u.ID, "role": u.Role, "tenant_id": u.TenantID, "exp": time.Now().Add(time.Duration(cfg.JWTExpireMinutes) * time.Minute).Unix()}
	return jwt.NewWithClaims(method, claims).SignedString([]byte(cfg.JWTSecret))
}

// Subject 校验 JWT 的签名、算法和有效期，返回非空的用户标识。
func Subject(cfg *config.Config, raw string) (string, error) {
	if cfg.JWTSecret == "" {
		return "", jwt.ErrTokenUnverifiable
	}
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, jwt.ErrTokenSignatureInvalid
		}
		return []byte(cfg.JWTSecret), nil
	}, jwt.WithValidMethods([]string{cfg.JWTAlgorithm}), jwt.WithExpirationRequired())
	if err != nil {
		return "", err
	}
	// 令牌中的角色和租户可能已变更，调用方只用用户标识查询当前权限。
	sub, err := claims.GetSubject()
	if err != nil || sub == "" {
		return "", jwt.ErrTokenInvalidSubject
	}
	return sub, nil
}
