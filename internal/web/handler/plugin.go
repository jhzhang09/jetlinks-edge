package handler

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/externalplugin"
)

const maxPluginUploadBytes int64 = 64 << 20 // 64 MiB

// PluginHandler 管理进程外热插拔插件。
//
// @author jhzhang
// @date 2026-09-22
type PluginHandler struct {
	manager     *externalplugin.Manager
	runner      *core.Runner
	allowUpload bool
}

// NewPluginHandler 创建插件管理处理器（默认允许上传/卸载，可通过 SetAllowUpload 收紧）。
func NewPluginHandler(manager *externalplugin.Manager, runner *core.Runner) *PluginHandler {
	return &PluginHandler{manager: manager, runner: runner, allowUpload: true}
}

// SetAllowUpload 控制是否允许通过 Web API 上传或卸载外部插件包。
func (h *PluginHandler) SetAllowUpload(allow bool) {
	h.allowUpload = allow
}

// List 返回当前已加载的外部插件。
func (h *PluginHandler) List(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"directory":   h.manager.Directory(),
		"items":       h.manager.List(),
		"errors":      h.manager.Errors(),
		"allowUpload": h.allowUpload,
	})
}

// Reload 重新扫描插件目录，并把变化应用到现有运行时。
func (h *PluginHandler) Reload(c *gin.Context) {
	changes, err := h.manager.Reload()
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.runner.ReconcileExtensionTypes(
		c.Request.Context(),
		changes.DriverTypes,
		changes.NorthTypes,
		changes.RemovedDriverTypes,
		changes.RemovedNorthTypes,
	); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"changes": changes,
		"items":   h.manager.List(),
		"errors":  h.manager.Errors(),
	})
}

// Upload 上传并安装 .tar.gz / .tgz / .zip 外部插件包，随后热重载运行时。
func (h *PluginHandler) Upload(c *gin.Context) {
	if !h.allowUpload {
		errResp(c, http.StatusForbidden, &simpleErr{msg: "plugin upload and uninstall are disabled by configuration"})
		return
	}
	extendRequestReadDeadline(c, largeTransferTimeout)
	extendRequestWriteDeadline(c, largeTransferTimeout)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxPluginUploadBytes+(1<<20))
	fh, err := c.FormFile("file")
	if err != nil {
		errResp(c, http.StatusBadRequest, fmt.Errorf("missing plugin bundle field 'file': %w", err))
		return
	}
	f, err := fh.Open()
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	defer func() { _ = f.Close() }()

	installed, changes, err := h.manager.InstallBundle(f, fh.Filename, maxPluginUploadBytes)
	if err != nil {
		switch {
		case errors.Is(err, externalplugin.ErrPluginBundleTooLarge):
			errResp(c, http.StatusRequestEntityTooLarge, err)
		case errors.Is(err, externalplugin.ErrBuiltinPluginConflict):
			errResp(c, http.StatusConflict, err)
		case errors.Is(err, externalplugin.ErrInvalidPluginBundle):
			errResp(c, http.StatusBadRequest, err)
		default:
			errResp(c, http.StatusInternalServerError, err)
		}
		return
	}
	if err := h.runner.ReconcileExtensionTypes(
		c.Request.Context(),
		changes.DriverTypes,
		changes.NorthTypes,
		changes.RemovedDriverTypes,
		changes.RemovedNorthTypes,
	); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"installed": installed,
		"changes":   changes,
		"items":     h.manager.List(),
		"errors":    h.manager.Errors(),
	})
}

// Delete 卸载指定的外部插件清单及其可执行文件，并热重载运行时。
func (h *PluginHandler) Delete(c *gin.Context) {
	if !h.allowUpload {
		errResp(c, http.StatusForbidden, &simpleErr{msg: "plugin upload and uninstall are disabled by configuration"})
		return
	}
	manifest := c.Param("manifest")
	changes, err := h.manager.RemovePlugin(manifest)
	if err != nil {
		switch {
		case errors.Is(err, externalplugin.ErrPluginNotFound):
			errResp(c, http.StatusNotFound, err)
		case errors.Is(err, externalplugin.ErrInvalidPluginBundle):
			errResp(c, http.StatusBadRequest, err)
		default:
			errResp(c, http.StatusInternalServerError, err)
		}
		return
	}
	if err := h.runner.ReconcileExtensionTypes(
		c.Request.Context(),
		changes.DriverTypes,
		changes.NorthTypes,
		changes.RemovedDriverTypes,
		changes.RemovedNorthTypes,
	); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"removed": manifest,
		"changes": changes,
		"items":   h.manager.List(),
		"errors":  h.manager.Errors(),
	})
}
