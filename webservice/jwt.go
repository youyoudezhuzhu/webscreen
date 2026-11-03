package webservice

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

type CustomClaims struct {
	Role string `json:"role"`
	jwt.RegisteredClaims
}

// GenerateToken issues a 2h session token signed with the persisted key.
func (wm *WebMaster) GenerateToken() (string, error) {
	expirationTime := time.Now().Add(2 * time.Hour)

	claims := &CustomClaims{
		Role: "admin",
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expirationTime),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Issuer:    "webscreen",
		},
	}

	wm.authMu.RLock()
	secret := wm.jwtSecret
	wm.authMu.RUnlock()

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(secret)
}

// HybridAuthMiddleware authenticates requests when a PIN is configured.
//
// It is installed unconditionally and checks the *current* auth mode on every
// request, so enabling a PIN from the settings page protects the very next
// request instead of waiting for a restart.
func (wm *WebMaster) HybridAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !wm.authEnabled() {
			c.Next()
			return
		}

		// Requests forwarded by the fnOS unified gateway were already
		// authenticated by fnOS (the gateway validates the session and injects
		// the trusted user headers). Only the gateway Unix-socket listener sets
		// X-WS-Gateway; the TCP listener strips it, so it cannot be spoofed.
		if c.GetHeader("X-WS-Gateway") == "1" && c.GetHeader("X-Trim-Userid") != "" {
			c.Next()
			return
		}

		var tokenString string

		// 1. 优先尝试从 Cookie 取
		tokenString, _ = c.Cookie("auth_token")

		// 2. 如果 Cookie 没有，尝试从 Header 取
		if tokenString == "" {
			authHeader := c.GetHeader("Authorization")
			if len(authHeader) > 7 && authHeader[:7] == "Bearer " {
				tokenString = authHeader[7:]
			}
		}

		// 3. 都没有，或者验证失败
		if tokenString == "" || !wm.validateToken(tokenString) {
			// 判断请求类型：如果是请求网页(Accept text/html)，跳转；如果是 API (Accept application/json)，返回 401
			accept := c.GetHeader("Accept")
			if strings.Contains(accept, "text/html") {
				c.Redirect(http.StatusFound, wm.baseFor(c)+"unlock")
			} else {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			}
			return
		}

		c.Next()
	}
}

func (wm *WebMaster) validateToken(tokenString string) bool {
	wm.authMu.RLock()
	secret := wm.jwtSecret
	wm.authMu.RUnlock()

	claims := &CustomClaims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return secret, nil
	}, jwt.WithValidMethods([]string{"HS256"}))

	if err != nil || !token.Valid {
		return false
	}
	return true
}
