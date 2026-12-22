package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

const maxBackupUploadBytes int64 = 128 << 20 // 128 MiB

// BackupHandler 提供 SQLite 在线快照备份的创建、上传、列表、下载、恢复与删除接口（仅管理员）。
type BackupHandler struct {
	store  *store.Store
	runner *core.Runner
	rules  *core.RuleEngine
}

// NewBackupHandler 构造备份处理器。
func NewBackupHandler(st *store.Store, runner *core.Runner, rules *core.RuleEngine) *BackupHandler {
	return &BackupHandler{store: st, runner: runner, rules: rules}
}

// List 列出已有的 SQLite 快照备份及当前备份策略状态。
func (h *BackupHandler) List(c *gin.Context) {
	items, err := h.store.ListBackups()
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	status := h.store.BackupStatus()
	c.JSON(http.StatusOK, gin.H{
		"supported": h.store.IsSQLite(),
		"driver":    h.store.DriverName(),
		"status":    status,
		"items":     items,
	})
}

// Create 触发一次在线快照备份并校验完整性与核心表结构。
func (h *BackupHandler) Create(c *gin.Context) {
	if !h.store.IsSQLite() {
		errResp(c, http.StatusBadRequest, store.ErrBackupUnsupported)
		return
	}
	extendRequestWriteDeadline(c, largeTransferTimeout)
	maxKeep := h.store.BackupStatus().MaxKeep
	if maxKeep <= 0 {
		maxKeep = 10
	}
	info, err := h.store.CreateBackup(c.Request.Context(), maxKeep)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, info)
}

// Upload 接收上传的 SQLite 快照文件，校验完整性及网关表结构后存入备份目录。
func (h *BackupHandler) Upload(c *gin.Context) {
	if !h.store.IsSQLite() {
		errResp(c, http.StatusBadRequest, store.ErrBackupUnsupported)
		return
	}
	extendRequestReadDeadline(c, largeTransferTimeout)
	extendRequestWriteDeadline(c, largeTransferTimeout)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBackupUploadBytes+(1<<20))
	fh, err := c.FormFile("file")
	if err != nil {
		errResp(c, http.StatusBadRequest, fmt.Errorf("missing backup file field 'file': %w", err))
		return
	}
	f, err := fh.Open()
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	defer func() { _ = f.Close() }()

	info, err := h.store.SaveUploadedBackup(f, fh.Filename, maxBackupUploadBytes)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrBackupTooLarge):
			errResp(c, http.StatusRequestEntityTooLarge, err)
		case errors.Is(err, store.ErrInvalidBackupFile), errors.Is(err, store.ErrBackupUnsupported):
			errResp(c, http.StatusBadRequest, err)
		default:
			errResp(c, http.StatusInternalServerError, err)
		}
		return
	}
	c.JSON(http.StatusOK, info)
}

// Restore 将指定快照恢复到当前 SQLite 数据库，期间安全暂停并重启 Runner，并自动生成 pre-restore 保护点。
func (h *BackupHandler) Restore(c *gin.Context) {
	if !h.store.IsSQLite() {
		errResp(c, http.StatusBadRequest, store.ErrBackupUnsupported)
		return
	}
	extendRequestWriteDeadline(c, largeTransferTimeout)
	name := c.Param("name")
	if h.runner != nil {
		h.runner.Stop()
	}
	res, err := h.store.RestoreFromBackup(c.Request.Context(), name)
	if h.runner != nil {
		// 无论恢复成功或失败均确保运行时重新拉起，避免网关停留在已停止状态。
		_ = h.runner.Start(context.Background())
	}
	if err != nil {
		switch {
		case errors.Is(err, store.ErrInvalidBackupName), errors.Is(err, store.ErrInvalidBackupFile), errors.Is(err, store.ErrBackupUnsupported):
			errResp(c, http.StatusBadRequest, err)
		case errors.Is(err, os.ErrNotExist):
			errResp(c, http.StatusNotFound, errNotFound)
		default:
			errResp(c, http.StatusInternalServerError, err)
		}
		return
	}
	if h.rules != nil {
		_ = h.rules.Reload(context.Background())
	}
	c.JSON(http.StatusOK, res)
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
	extendRequestWriteDeadline(c, largeTransferTimeout)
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
