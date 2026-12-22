package handler

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

const largeTransferTimeout = 10 * time.Minute

func extendRequestReadDeadline(c *gin.Context, d time.Duration) {
	if c == nil || c.Writer == nil || d <= 0 {
		return
	}
	_ = http.NewResponseController(c.Writer).SetReadDeadline(time.Now().Add(d))
}

func extendRequestWriteDeadline(c *gin.Context, d time.Duration) {
	if c == nil || c.Writer == nil || d <= 0 {
		return
	}
	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(d))
}
