package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

var secret = []byte("test-secret-test-secret-test-secret")

func sign(t *testing.T, key []byte, m jwt.SigningMethod, c Claims) string {
	t.Helper()
	s, err := jwt.NewWithClaims(m, c).SignedString(key)
	require.NoError(t, err)
	return s
}

func claims(sub, aud, kind string, exp time.Time) Claims {
	return Claims{Kind: kind, RegisteredClaims: jwt.RegisteredClaims{
		Subject: sub, Audience: jwt.ClaimStrings{aud}, ExpiresAt: jwt.NewNumericDate(exp), ID: ids.NewULID(),
	}}
}

func TestJWTVerify(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	v := &JWT{Secret: secret, Now: func() time.Time { return now }}
	uid := ids.NewULID()

	p, err := v.Verify(context.Background(), sign(t, secret, jwt.SigningMethodHS256, claims(uid, "user", "human", now.Add(15*time.Minute))))
	require.NoError(t, err)
	require.Equal(t, Principal{UserID: uid, Kind: "human"}, p)

	bad := map[string]string{
		"expired":     sign(t, secret, jwt.SigningMethodHS256, claims(uid, "user", "human", now.Add(-time.Second))),
		"admin aud":   sign(t, secret, jwt.SigningMethodHS256, claims(uid, "admin", "human", now.Add(time.Minute))),
		"other key":   sign(t, []byte("another-secret-another-secret-xx"), jwt.SigningMethodHS256, claims(uid, "user", "human", now.Add(time.Minute))),
		"HS512":       sign(t, secret, jwt.SigningMethodHS512, claims(uid, "user", "human", now.Add(time.Minute))),
		"bad subject": sign(t, secret, jwt.SigningMethodHS256, claims("me", "user", "human", now.Add(time.Minute))),
		"bad kind":    sign(t, secret, jwt.SigningMethodHS256, claims(uid, "user", "robot", now.Add(time.Minute))),
		"garbage":     "a.b.c",
		"no jti": func() string {
			c := claims(uid, "user", "human", now.Add(time.Minute))
			c.ID = ""
			return sign(t, secret, jwt.SigningMethodHS256, c)
		}(),
	}
	for name, tok := range bad {
		_, err := v.Verify(context.Background(), tok)
		require.Error(t, err, name)
	}
	_, err = (&JWT{}).Verify(context.Background(), "x")
	require.Error(t, err, "no secret configured → reject")
}

type fixed struct{ p Principal }

func (f fixed) Verify(context.Context, string) (Principal, error) { return f.p, nil }

func TestRequiredMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uid := ids.NewULID()
	e := gin.New()
	e.GET("/x", Required(&JWT{Secret: secret}), func(c *gin.Context) {
		p, ok := FromContext(c.Request.Context())
		require.True(t, ok)
		c.String(http.StatusOK, p.UserID)
	})
	e.GET("/y", Required(fixed{Principal{UserID: uid, Kind: "human"}}), func(c *gin.Context) {
		p, _ := FromContext(c.Request.Context())
		c.String(http.StatusOK, p.UserID)
	})
	do := func(path, hdr string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r = r.WithContext(logging.WithRequestID(r.Context(), "req-12345678"))
		if hdr != "" {
			r.Header.Set("Authorization", hdr)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		return w
	}
	code := func(w *httptest.ResponseRecorder) string {
		var b map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &b))
		return b["code"].(string)
	}

	w := do("/x", "")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, "LOGIN_REQUIRED", code(w), "guest → login prompt")

	w = do("/x", "Bearer nonsense")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, "UNAUTHENTICATED", code(w))

	w = do("/x", "Basic abc")
	require.Equal(t, "UNAUTHENTICATED", code(w))

	w = do("/y", "Bearer anything")
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, uid, w.Body.String())
}
