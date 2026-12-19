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

// AuditMutations 记录已登录用户的写操作。不读取、不保存请求体。
func AuditMutations(insert func(entry *core.AuditEntry) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		if insert == nil || !isMutating(c.Request.Method) {
			return
		}
		entry := &core.AuditEntry{
			Time:     time.Now(),
			Username: c.GetString("username"),
			Role:     c.GetString("role"),
			Method:   c.Request.Method,
			Path:     c.Request.URL.Path,
			Status:   c.Writer.Status(),
			ClientIP: peerIP(c.Request.RemoteAddr).String(),
		}
		if err := insert(entry); err != nil {
			zap.L().Warn("write audit log failed", zap.Error(err))
		}
	}
}

func isMutating(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}
