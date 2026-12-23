package middleware

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const uid = "11111111-1111-1111-1111-111111111111"

func TestVerify(t *testing.T) {
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	b64 := base64.RawURLEncoding.EncodeToString
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{
			"kid": "k1", "kty": "EC", "crv": "P-256",
			"x": b64(priv.X.FillBytes(make([]byte, 32))), "y": b64(priv.Y.FillBytes(make([]byte, 32))),
		}}})
	}))
	defer srv.Close()
	v := NewVerifier(srv.URL, "hs-secret")

	sign := func(m jwt.SigningMethod, key any, mut func(jwt.MapClaims)) string {
		cl := jwt.MapClaims{"sub": uid, "iss": srv.URL + "/auth/v1", "aud": "authenticated", "exp": time.Now().Add(time.Hour).Unix()}
		if mut != nil {
			mut(cl)
		}
		tok := jwt.NewWithClaims(m, cl)
		tok.Header["kid"] = "k1"
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	hs := jwt.SigningMethodHS256
	for name, tc := range map[string]struct {
		tok string
		ok  bool
	}{
		"es256":    {sign(jwt.SigningMethodES256, priv, nil), true},
		"hs256":    {sign(hs, []byte("hs-secret"), nil), true},
		"错误密钥":     {sign(hs, []byte("wrong"), nil), false},
		"已过期":      {sign(hs, []byte("hs-secret"), func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Hour).Unix() }), false},
		"无过期时间":    {sign(hs, []byte("hs-secret"), func(c jwt.MapClaims) { delete(c, "exp") }), false},
		"anon key": {sign(hs, []byte("hs-secret"), func(c jwt.MapClaims) { c["aud"] = "anon" }), false},
		"其他项目":     {sign(hs, []byte("hs-secret"), func(c jwt.MapClaims) { c["iss"] = "https://evil" }), false},
		"none":     {sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, nil), false},
	} {
		id, err := v.Verify(context.Background(), tc.tok)
		if (err == nil) != tc.ok || (tc.ok && id != uid) {
			t.Errorf("%s: id=%q err=%v", name, id, err)
		}
	}
	// 未配置共享密钥时，用空密钥签出的 HS256 token 必须被拒绝
	if _, err := NewVerifier(srv.URL, "").Verify(context.Background(), sign(hs, []byte{}, nil)); err == nil {
		t.Error("空 HS256 密钥不应通过")
	}
}
