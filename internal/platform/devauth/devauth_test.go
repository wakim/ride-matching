package devauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var secret = []byte("test-dev-secret")

func TestIssueVerifyRoles(t *testing.T) {
	now := time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		role Role
		id   int
	}{
		{RoleOps, 0}, {RoleDriver, 42}, {RolePassenger, 7},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			token, err := Issue(secret, tc.role, tc.id, now, TokenTTL)
			require.NoError(t, err)
			claims, err := Verify(secret, token, now)
			require.NoError(t, err)
			assert.Equal(t, tc.role, claims.Role)
			assert.Equal(t, tc.id, claims.DriverID+claims.PassengerID)
			assert.Equal(t, TokenTTL, claims.ExpiresAt.Sub(now))
		})
	}
}

func TestVerifyRejectsBadTokens(t *testing.T) {
	now := time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC)
	token, err := Issue(secret, RoleDriver, 42, now, TokenTTL)
	require.NoError(t, err)

	_, err = Verify(secret, token, now.Add(TokenTTL+time.Second))
	require.ErrorIs(t, err, ErrInvalidToken)
	_, err = Verify([]byte("wrong"), token, now)
	require.ErrorIs(t, err, ErrInvalidToken)
	_, err = Verify(secret, "not-a-jwt", now)
	require.ErrorIs(t, err, ErrInvalidToken)

	// alg: none is never accepted.
	noneToken, err := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"role": "ops", "exp": now.Add(time.Hour).Unix(),
	}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	require.NoError(t, err)
	_, err = Verify(secret, noneToken, now)
	require.ErrorIs(t, err, ErrInvalidToken)

	// Unknown role and missing id are rejected even when correctly signed.
	bad, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"role": "hacker", "exp": now.Add(time.Hour).Unix(),
	}).SignedString(secret)
	require.NoError(t, err)
	_, err = Verify(secret, bad, now)
	require.ErrorIs(t, err, ErrInvalidToken)
}

func TestIssueRejectsInvalidInput(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		role Role
		id   int
	}{{Role("hacker"), 1}, {RoleDriver, 0}, {RolePassenger, -1}} {
		_, err := Issue(secret, tc.role, tc.id, now, TokenTTL)
		require.Error(t, err)
	}
}

func TestMiddleware(t *testing.T) {
	var got *Claims
	handler := Middleware(secret, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = ClaimsFrom(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))

	token, err := Issue(secret, RoleDriver, 42, time.Now(), TokenTTL)
	require.NoError(t, err)

	t.Run("no header", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
		var body map[string]string
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.Equal(t, "unauthorized", body["error"])
	})

	t.Run("valid header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusNoContent, rec.Code)
		require.NotNil(t, got)
		assert.Equal(t, RoleDriver, got.Role)
		assert.Equal(t, 42, got.DriverID)
	})

	t.Run("bad header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer garbage")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
	})

	_, ok := ClaimsFrom(context.Background())
	assert.False(t, ok)
	assert.True(t, errors.Is(ErrInvalidToken, ErrInvalidToken))
}
