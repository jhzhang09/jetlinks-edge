package middleware

import (
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

// Author: jhzhang
// Date: 2026-12-19

// MetricsAccess 按模式保护 /metrics。判断来源时只看 TCP 对端，不相信转发头。
// mode: open（默认）、localhost、private、auth。
func MetricsAccess(mode string, authn gin.HandlerFunc) gin.HandlerFunc {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "auth":
		if authn == nil {
			return denyMetrics
		}
		return authn
	case "localhost":
		return requirePeer(func(ip net.IP) bool { return ip != nil && ip.IsLoopback() })
	case "private":
		return requirePeer(func(ip net.IP) bool {
			return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
		})
	default:
		return func(c *gin.Context) { c.Next() }
	}
}

func denyMetrics(c *gin.Context) {
	c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "metrics disabled"})
}

func requirePeer(allow func(net.IP) bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !allow(peerIP(c.Request.RemoteAddr)) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "metrics forbidden"})
			return
		}
		c.Next()
	}
}

func peerIP(remoteAddr string) net.IP {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	return net.ParseIP(host)
}

func peerIPString(remoteAddr string) string {
	ip := peerIP(remoteAddr)
	if ip == nil {
		return ""
	}
	return ip.String()
}

// AuditMutations 记录已登录用户的写操作。不读取、不保存请求体。
// 高频只读/诊断类 POST（如 SSE ticket、连接测试、主动读、规则试运行、dryRun 导入）不写入审计。
func AuditMutations(insert func(entry *core.AuditEntry) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		if insert == nil || !shouldAudit(c) {
			return
		}
		entry := &core.AuditEntry{
			Time:     time.Now(),
			Username: c.GetString("username"),
			Role:     c.GetString("role"),
			Method:   c.Request.Method,
			Path:     c.Request.URL.Path,
			Status:   c.Writer.Status(),
			ClientIP: peerIPString(c.Request.RemoteAddr),
		}
		if err := insert(entry); err != nil {
			zap.L().Warn("write audit log failed", zap.Error(err))
		}
	}
}

func shouldAudit(c *gin.Context) bool {
	if !isMutating(c.Request.Method) {
		return false
	}
	if c.Request.Method != http.MethodPost {
		return true
	}
	route := c.FullPath()
	rawPath := c.Request.URL.Path
	switch route {
	case "/api/v1/stream/ticket", "/api/v1/connections/test", "/api/v1/tags/:id/read", "/api/v1/rules/:id/test":
		return false
	case "/api/v1/groups/:id/tags/import":
		return !strings.EqualFold(strings.TrimSpace(c.Query("dryRun")), "true")
	}
	if route == "" {
		switch rawPath {
		case "/api/v1/stream/ticket", "/api/v1/connections/test":
			return false
		}
		parts := strings.Split(strings.TrimPrefix(rawPath, "/"), "/")
		if len(parts) == 5 && parts[0] == "api" && parts[1] == "v1" && (parts[2] == "tags" && parts[4] == "read" || parts[2] == "rules" && parts[4] == "test") {
			return false
		}
		if len(parts) == 6 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "groups" && parts[4] == "tags" && parts[5] == "import" {
			return !strings.EqualFold(strings.TrimSpace(c.Query("dryRun")), "true")
		}
	}
	return true
}

func isMutating(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}
