package handler

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/auth"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

var validUsernameRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{2,64}$`)

// UserHandler 提供最小可用的多用户 RBAC 管理 API（仅管理员可访问）。
type UserHandler struct {
	store      *store.Store
	production bool
}

// NewUserHandler 构造用户管理处理器。
func NewUserHandler(st *store.Store, production bool) *UserHandler {
	return &UserHandler{store: st, production: production}
}

// List 列出系统内全部用户（不含密码哈希）。
func (h *UserHandler) List(c *gin.Context) {
	users, err := h.store.ListUsers(c.Request.Context())
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": users})
}

// Create 创建新用户（默认角色 viewer）。
func (h *UserHandler) Create(c *gin.Context) {
	var req struct {
		Username string `json:"username" binding:"required"`
		Password string `json:"password" binding:"required"`
		Role     string `json:"role"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	username := strings.TrimSpace(req.Username)
	if !validUsernameRe.MatchString(username) {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "username must be 2-64 chars of letters, digits, '.', '_' or '-'"})
		return
	}
	role := strings.TrimSpace(req.Role)
	if role == "" {
		role = auth.RoleViewer
	}
	if !auth.ValidRole(role) {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "role must be 'admin' or 'viewer'"})
		return
	}
	if err := auth.ValidatePassword(req.Password, h.production); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	u := &auth.User{
		Username:     username,
		PasswordHash: hash,
		Role:         role,
		TokenVersion: 1,
	}
	if err := h.store.CreateUser(c.Request.Context(), u); err != nil {
		if errors.Is(err, store.ErrUserAlreadyExists) {
			errResp(c, http.StatusConflict, err)
			return
		}
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusCreated, u)
}

// Update 更新用户角色和/或重置密码。
func (h *UserHandler) Update(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "user id is required"})
		return
	}
	var req struct {
		Role     *string `json:"role"`
		Password *string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if req.Role == nil && (req.Password == nil || *req.Password == "") {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "role or password is required"})
		return
	}

	var rolePtr *string
	if req.Role != nil {
		role := strings.TrimSpace(*req.Role)
		if !auth.ValidRole(role) {
			errResp(c, http.StatusBadRequest, &simpleErr{msg: "role must be 'admin' or 'viewer'"})
			return
		}
		if id == c.GetString("userId") && role != auth.RoleAdmin {
			errResp(c, http.StatusBadRequest, &simpleErr{msg: "cannot demote the currently logged-in admin"})
			return
		}
		rolePtr = &role
	}

	var hashPtr *string
	if req.Password != nil && *req.Password != "" {
		if err := auth.ValidatePassword(*req.Password, h.production); err != nil {
			errResp(c, http.StatusBadRequest, err)
			return
		}
		hash, err := auth.HashPassword(*req.Password)
		if err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
		hashPtr = &hash
	}

	updated, err := h.store.UpdateUser(c.Request.Context(), id, rolePtr, hashPtr)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrUserNotFound):
			errResp(c, http.StatusNotFound, err)
		case errors.Is(err, store.ErrLastAdmin):
			errResp(c, http.StatusConflict, err)
		default:
			errResp(c, http.StatusInternalServerError, err)
		}
		return
	}
	c.JSON(http.StatusOK, updated)
}

// Delete 删除指定用户（禁止删除当前登录账号或系统最后一个管理员）。
func (h *UserHandler) Delete(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "user id is required"})
		return
	}
	if id == c.GetString("userId") {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "cannot delete the currently logged-in user"})
		return
	}
	if err := h.store.DeleteUser(c.Request.Context(), id); err != nil {
		switch {
		case errors.Is(err, store.ErrUserNotFound):
			errResp(c, http.StatusNotFound, err)
		case errors.Is(err, store.ErrLastAdmin):
			errResp(c, http.StatusConflict, err)
		default:
			errResp(c, http.StatusInternalServerError, err)
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": id})
}
