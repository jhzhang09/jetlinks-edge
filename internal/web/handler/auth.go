// Package handler 提供 Web API 处理器。
package handler

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/auth"
	"github.com/jhzhang09/jetlinks-edge/internal/config"
)

// AuthHandler 鉴权相关。
type AuthHandler struct {
	auth *auth.Service
	cfg  *config.Config
}

// NewAuthHandler 构造器。
func NewAuthHandler(authSvc *auth.Service, cfg *config.Config) *AuthHandler {
	return &AuthHandler{auth: authSvc, cfg: cfg}
}

// Login 登录。
func (h *AuthHandler) Login(c *gin.Context) {
	var req struct {
		Username string `json:"username" binding:"required"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	tk, u, err := h.auth.Login(c.Request.Context(), req.Username, req.Password)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"token":  tk,
		"user":   u,
		"ttlSec": int(h.cfg.Web.TokenTTL.Seconds()),
	})
}

// Me 当前登录用户信息。
func (h *AuthHandler) Me(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"id":       c.GetString("userId"),
		"username": c.GetString("username"),
		"role":     c.GetString("role"),
	})
}

// ChangePassword 修改当前登录用户的密码。
// @author jhzhang
// @date 2026-06-13
func (h *AuthHandler) ChangePassword(c *gin.Context) {
	var req struct {
		OldPassword string `json:"oldPassword" binding:"required"`
		NewPassword string `json:"newPassword" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	userID := c.GetString("userId")
	if userID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	if err := h.auth.ChangePassword(c.Request.Context(), userID, req.OldPassword, req.NewPassword); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "password updated successfully"})
}

// Logout 在服务端吊销当前用户的历史 JWT 与待消费 SSE 票据。
func (h *AuthHandler) Logout(c *gin.Context) {
	userID := c.GetString("userId")
	if userID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	if err := h.auth.Logout(c.Request.Context(), userID); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "logged out"})
}

// errResp 统一错误响应。
func errResp(c *gin.Context, code int, err error) {
	if err == nil {
		err = errors.New("unknown error")
	}
	c.JSON(code, gin.H{"error": err.Error()})
}
