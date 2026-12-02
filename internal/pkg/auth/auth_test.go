package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"njudilab/internal/model"
)

func TestJWTAcceptsOnlyValidHS256Token(t *testing.T) {
	secret := "0123456789abcdef0123456789abcdef"
	manager := NewManager(secret, 1)
	u := &model.User{ID: 7, StudentID: "1001", Role: model.RoleStudent, AuthVersion: 3}

	token, exp, err := manager.Sign(u)
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	if time.Until(exp) <= 0 {
		t.Fatal("过期时间应在未来")
	}
	claims, err := manager.Parse(token)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if claims.UID != u.ID || claims.AuthVersion != u.AuthVersion || claims.StudentID != u.StudentID {
		t.Fatalf("claims 不匹配: %+v", claims)
	}

	other := NewManager("ffffffffffffffffffffffffffffffff", 1)
	if _, err := other.Parse(token); err == nil {
		t.Fatal("错误密钥签发的令牌应被拒绝")
	}

	noExp, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"uid": 7}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Parse(noExp); err == nil {
		t.Fatal("缺少 exp 的令牌应被拒绝")
	}

	hs384, err := jwt.NewWithClaims(jwt.SigningMethodHS384, jwt.MapClaims{
		"uid": 7, "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Parse(hs384); err == nil {
		t.Fatal("HS384 令牌应被拒绝")
	}

	none := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"uid": 7, "exp": time.Now().Add(time.Hour).Unix(),
	})
	rawNone, err := none.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Parse(rawNone); err == nil {
		t.Fatal("alg=none 令牌应被拒绝")
	}
}

func TestValidatePassword(t *testing.T) {
	cases := []struct {
		name string
		pw   string
		ok   bool
	}{
		{"7 个字符", "1234567", false},
		{"8 个字符", "12345678", true},
		{"24 个汉字 72 字节", "密密密密密密密密密密密密密密密密密密密密密密密密", true},
		{"25 个汉字 75 字节", "密密密密密密密密密密密密密密密密密密密密密密密密密", false},
		{"72 个 ASCII", "a1234567" + repeat("b", 64), true},
	}
	for _, tc := range cases {
		if err := ValidatePassword(tc.pw); (err == nil) != tc.ok {
			t.Errorf("%s: ValidatePassword err=%v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

func repeat(s string, n int) string {
	out := make([]byte, 0, len(s)*n)
	for range n {
		out = append(out, s...)
	}
	return string(out)
}
