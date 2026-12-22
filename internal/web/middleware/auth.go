// Package middleware 提供 gin 中间件。
package middleware

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/jhzhang09/jetlinks-edge/internal/auth"
)

// JWTAuth 校验请求头中的 JWT，并核验服务端 TokenVersion。
func JWTAuth(authSvc *auth.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.GetHeader("Authorization")
		if !strings.HasPrefix(header, "Bearer ") {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing bearer token"})
			return
		}
		tk := strings.TrimPrefix(header, "Bearer ")
		claims, err := authSvc.Authenticate(c.Request.Context(), tk)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid token"})
			return
		}
		c.Set("claims", claims)
		c.Set("userId", claims.UserID)
		c.Set("username", claims.Username)
		c.Set("role", claims.Role)
		c.Next()
	}
}

// RequireRole 限制只有指定角色可以访问管理操作。
func RequireRole(roles ...string) gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(roles))
	for _, role := range roles {
		allowed[role] = struct{}{}
	}
	return func(c *gin.Context) {
		if _, ok := allowed[c.GetString("role")]; !ok {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "insufficient permissions"})
			return
		}
		c.Next()
	}
}

// LoginRateLimit 按客户端地址限制登录尝试，避免并发请求绕过计数及缓存打满导致全局拒绝服务。
func LoginRateLimit(maxAttempts int, window time.Duration) gin.HandlerFunc {
	type attempt struct {
		count int
		reset time.Time
	}
	const maxTrackedClients = 4096
	var mu sync.Mutex
	attempts := make(map[string]attempt)
	return func(c *gin.Context) {
		now := time.Now()
		key := c.ClientIP()
		mu.Lock()
		entry := attempts[key]
		blocked := !entry.reset.IsZero() && now.Before(entry.reset) && entry.count >= maxAttempts
		mu.Unlock()
		if blocked {
			c.Header("Retry-After", "60")
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "too many login attempts"})
			return
		}

		c.Next()

		status := c.Writer.Status()
		mu.Lock()
		defer mu.Unlock()
		if status == http.StatusUnauthorized {
			cur := attempts[key]
			if cur.reset.IsZero() || !now.Before(cur.reset) {
				cur = attempt{reset: now.Add(window)}
			}
			cur.count++
			if _, exists := attempts[key]; !exists && len(attempts) >= maxTrackedClients {
				for client, item := range attempts {
					if !now.Before(item.reset) {
						delete(attempts, client)
					}
				}
				if len(attempts) >= maxTrackedClients {
					var oldestClient string
					var oldestReset time.Time
					for client, item := range attempts {
						if oldestClient == "" || item.reset.Before(oldestReset) {
							oldestClient = client
							oldestReset = item.reset
						}
					}
					if oldestClient != "" {
						delete(attempts, oldestClient)
					}
				}
			}
			attempts[key] = cur
		} else if status < http.StatusBadRequest {
			delete(attempts, key)
		}
	}
}

// SecurityHeaders 为管理界面和 API 设置同源安全策略。
func SecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if c.Request != nil && c.Request.TLS != nil {
			c.Header("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		c.Next()
	}
}

// ZapLogger 简易访问日志。
func ZapLogger(l *zap.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		log := l
		if log == nil {
			log = zap.L()
		}
		path := c.Request.URL.Path
		if strings.HasPrefix(path, "/healthz") {
			c.Next()
			return
		}
		startedAt := time.Now()
		c.Next()
		log.Info("http",
			zap.String("method", c.Request.Method),
			zap.String("path", path),
			zap.Int("status", c.Writer.Status()),
			zap.Duration("latency", time.Since(startedAt)),
			zap.String("client", c.ClientIP()),
		)
	}
}
