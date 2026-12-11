package devauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Role is one of the dev roles (http-api.md).
type Role string

const (
	RoleOps       Role = "ops"
	RoleDriver    Role = "driver"
	RolePassenger Role = "passenger"
)

// TokenTTL is the lifetime of a dev token.
const TokenTTL = 12 * time.Hour

// ErrInvalidToken is returned for every rejected token.
var ErrInvalidToken = errors.New("devauth: invalid token")

// Claims is the JWT payload. Only exp and iat from RegisteredClaims are used.
type Claims struct {
	Role        Role `json:"role"`
	DriverID    int  `json:"driver_id,omitempty"`
	PassengerID int  `json:"passenger_id,omitempty"`
	jwt.RegisteredClaims
}

func validRole(role Role) bool {
	return role == RoleOps || role == RoleDriver || role == RolePassenger
}

// Issue signs a new HS256 token. drivers/passengers require id > 0; ops
// ignores it.
func Issue(secret []byte, role Role, id int, now time.Time, ttl time.Duration) (string, error) {
	if !validRole(role) || (role != RoleOps && id <= 0) {
		return "", fmt.Errorf("%w: invalid role or id", ErrInvalidToken)
	}
	claims := Claims{
		Role: role,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
	}
	switch role {
	case RoleDriver:
		claims.DriverID = id
	case RolePassenger:
		claims.PassengerID = id
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)
	if err != nil {
		return "", fmt.Errorf("devauth: sign token: %w", err)
	}
	return token, nil
}

// Verify accepts only HS256 with an exp claim and a known role.
func Verify(secret []byte, token string, now time.Time) (*Claims, error) {
	claims := &Claims{}
	parsed, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) {
		return secret, nil
	},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithTimeFunc(func() time.Time { return now }),
	)
	if err != nil || !parsed.Valid || claims.ExpiresAt == nil || !validRole(claims.Role) {
		return nil, fmt.Errorf("%w: invalid token", ErrInvalidToken)
	}
	if claims.Role == RoleDriver && claims.DriverID <= 0 {
		return nil, fmt.Errorf("%w: missing driver_id", ErrInvalidToken)
	}
	if claims.Role == RolePassenger && claims.PassengerID <= 0 {
		return nil, fmt.Errorf("%w: missing passenger_id", ErrInvalidToken)
	}
	return claims, nil
}

type claimsKey struct{}

// Middleware reads "Authorization: Bearer <jwt>" and puts *Claims in the
// request context. Missing or invalid tokens get 401 {"error":"unauthorized"}.
func Middleware(secret []byte, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		parts := strings.Fields(header)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			writeUnauthorized(w)
			return
		}
		claims, err := Verify(secret, parts[1], time.Now())
		if err != nil {
			writeUnauthorized(w)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), claimsKey{}, claims)))
	})
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	body, _ := json.Marshal(map[string]string{"error": "unauthorized", "message": "invalid or missing token"})
	_, _ = w.Write(body)
}

// ClaimsFrom returns the claims installed by Middleware.
func ClaimsFrom(ctx context.Context) (*Claims, bool) {
	claims, ok := ctx.Value(claimsKey{}).(*Claims)
	return claims, ok
}
