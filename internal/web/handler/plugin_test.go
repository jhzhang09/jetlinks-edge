package handler

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/externalplugin"
)

func TestPluginHandlerAllowUploadGuard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mgr := externalplugin.NewManager(t.TempDir(), nil, nil)
	h := NewPluginHandler(mgr, nil)
	h.SetAllowUpload(false)

	r := gin.New()
	r.GET("/plugins", h.List)
	r.POST("/plugins/upload", h.Upload)
	r.DELETE("/plugins/:manifest", h.Delete)

	// List advertises allowUpload: false.
	listRec := httptest.NewRecorder()
	r.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/plugins", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on list, got %d", listRec.Code)
	}
	var listBody map[string]interface{}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listBody); err != nil {
		t.Fatal(err)
	}
	if allow, ok := listBody["allowUpload"].(bool); !ok || allow {
		t.Fatalf("expected allowUpload=false in list response, got %#v", listBody["allowUpload"])
	}

	// Upload is rejected with 403.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "plugin.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("not-even-read"))
	_ = mw.Close()
	upReq := httptest.NewRequest(http.MethodPost, "/plugins/upload", &body)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upRec := httptest.NewRecorder()
	r.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on disabled upload, got %d %s", upRec.Code, upRec.Body.String())
	}

	// Delete is rejected with 403.
	delRec := httptest.NewRecorder()
	r.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/plugins/example.json", nil))
	if delRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on disabled delete, got %d %s", delRec.Code, delRec.Body.String())
	}
}
