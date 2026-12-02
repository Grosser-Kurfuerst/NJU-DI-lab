package auth

import (
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"njudilab/internal/model"
)

// Claims 是平台签发的 JWT 载荷。
type Claims struct {
	UID         int64  `json:"uid"`
	StudentID   string `json:"student_id"`
	Role        string `json:"role"`
	AuthVersion int    `json:"auth_version"`
	jwt.RegisteredClaims
}

// Manager 负责 HS256 JWT 的签发与校验。
type Manager struct {
	secret []byte
	ttl    time.Duration
}

// NewManager 构造 JWT 管理器。
func NewManager(secret string, ttlHours int) *Manager {
	return &Manager{secret: []byte(secret), ttl: time.Duration(ttlHours) * time.Hour}
}

// Sign 为指定用户签发令牌并返回过期时间。
func (m *Manager) Sign(u *model.User) (string, time.Time, error) {
	now := time.Now().UTC()
	exp := now.Add(m.ttl)
	claims := Claims{
		UID:         u.ID,
		StudentID:   u.StudentID,
		Role:        u.Role,
		AuthVersion: u.AuthVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    "njudilab",
			Subject:   u.StudentID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	raw, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(m.secret)
	if err != nil {
		return "", time.Time{}, err
	}
	return raw, exp, nil
}

// Parse 仅接受 HS256 且必须包含有效 exp 的令牌。
func (m *Manager) Parse(raw string) (*Claims, error) {
	claims := &Claims{}
	token, err := jwt.ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) {
		if t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, fmt.Errorf("不支持的签名算法 %s", t.Method.Alg())
		}
		return m.secret, nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithExpirationRequired())
	if err != nil {
		return nil, err
	}
	if !token.Valid {
		return nil, fmt.Errorf("无效令牌")
	}
	return claims, nil
}
