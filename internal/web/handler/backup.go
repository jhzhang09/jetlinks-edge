package handler

import (
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

const defaultMaxBackups = 10

// BackupHandler 提供 SQLite 在线快照备份的创建、列表、下载与删除接口（仅管理员）。
type BackupHandler struct {
	store *store.Store
}

// NewBackupHandler 构造备份处理器。
func NewBackupHandler(st *store.Store) *BackupHandler {
	return &BackupHandler{store: st}
}

// List 列出已有的 SQLite 快照备份。
func (h *BackupHandler) List(c *gin.Context) {
	items, err := h.store.ListBackups()
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"supported": h.store.IsSQLite(),
		"driver":    h.store.DriverName(),
		"items":     items,
	})
}

// Create 触发一次在线快照备份并校验完整性。
func (h *BackupHandler) Create(c *gin.Context) {
	if !h.store.IsSQLite() {
		errResp(c, http.StatusBadRequest, store.ErrBackupUnsupported)
		return
	}
	info, err := h.store.CreateBackup(c.Request.Context(), defaultMaxBackups)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, info)
}

// Download 安全下载指定的快照文件。
func (h *BackupHandler) Download(c *gin.Context) {
	name := c.Param("name")
	path, err := h.store.ResolveBackupPath(name)
	if err != nil {
		if errors.Is(err, store.ErrInvalidBackupName) || errors.Is(err, store.ErrBackupUnsupported) {
			errResp(c, http.StatusBadRequest, err)
			return
		}
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			errResp(c, http.StatusNotFound, errNotFound)
			return
		}
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	c.Header("Content-Type", "application/octet-stream")
	c.File(path)
}

// Delete 删除指定的快照文件。
func (h *BackupHandler) Delete(c *gin.Context) {
	name := c.Param("name")
	err := h.store.DeleteBackup(name)
	if err != nil {
		if errors.Is(err, store.ErrInvalidBackupName) || errors.Is(err, store.ErrBackupUnsupported) {
			errResp(c, http.StatusBadRequest, err)
			return
		}
		if errors.Is(err, os.ErrNotExist) {
			errResp(c, http.StatusNotFound, errNotFound)
			return
		}
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"name": name, "deleted": true})
}
