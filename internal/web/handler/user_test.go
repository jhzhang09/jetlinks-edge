package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/auth"
	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
	"github.com/jhzhang09/jetlinks-edge/internal/web/middleware"
)

func TestUserRBACAndLogoutLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st, err := store.New(config.StorageConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := st.SeedDefaultUser("admin", "admin-pass-1"); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{Web: config.WebConfig{TokenTTL: time.Hour, Production: false}}
	authSvc := auth.NewService(st, "test-jwt-secret-123456", time.Hour, false)
	authH := NewAuthHandler(authSvc, cfg)
	userH := NewUserHandler(st, false)
	groupH := NewGroupHandler(nil, st)
	auditH := NewAuditHandler(st)

	r := gin.New()
	api := r.Group("/api/v1")
	api.POST("/auth/login", authH.Login)

	authGroup := api.Group("")
	authGroup.Use(middleware.JWTAuth(authSvc))
	authGroup.POST("/auth/logout", authH.Logout)
	authGroup.GET("/groups", groupH.List)
	authGroup.POST("/groups", middleware.RequireRole("admin"), groupH.Create)
	authGroup.GET("/audit", middleware.RequireRole("admin"), auditH.List)
	authGroup.GET("/users", middleware.RequireRole("admin"), userH.List)
	authGroup.POST("/users", middleware.RequireRole("admin"), userH.Create)
	authGroup.PUT("/users/:id", middleware.RequireRole("admin"), userH.Update)
	authGroup.DELETE("/users/:id", middleware.RequireRole("admin"), userH.Delete)

	doJSON := func(method, path, token string, body interface{}) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// Admin logs in.
	loginRec := doJSON(http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"username": "admin",
		"password": "admin-pass-1",
	})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		Token string    `json:"token"`
		User  auth.User `json:"user"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	adminToken := loginResp.Token

	// Admin creates viewer user.
	createRec := doJSON(http.MethodPost, "/api/v1/users", adminToken, map[string]string{
		"username": "viewer1",
		"password": "viewer-pass-1",
		"role":     "viewer",
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create viewer failed: %d %s", createRec.Code, createRec.Body.String())
	}
	var createdViewer auth.User
	_ = json.Unmarshal(createRec.Body.Bytes(), &createdViewer)

	// Duplicate username -> 409.
	dupRec := doJSON(http.MethodPost, "/api/v1/users", adminToken, map[string]string{
		"username": "viewer1",
		"password": "viewer-pass-1",
	})
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate username, got %d", dupRec.Code)
	}

	// Self-demote and self-delete are rejected with 400.
	if rec := doJSON(http.MethodPut, "/api/v1/users/admin", adminToken, map[string]string{"role": "viewer"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on self-demote, got %d", rec.Code)
	}
	if rec := doJSON(http.MethodDelete, "/api/v1/users/admin", adminToken, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on self-delete, got %d", rec.Code)
	}

	// Viewer logs in: can read /groups, forbidden on /users, /audit, POST /groups.
	viewerLogin := doJSON(http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"username": "viewer1",
		"password": "viewer-pass-1",
	})
	if viewerLogin.Code != http.StatusOK {
		t.Fatalf("viewer login failed: %d", viewerLogin.Code)
	}
	var viewerResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(viewerLogin.Body.Bytes(), &viewerResp)
	viewerToken := viewerResp.Token

	if rec := doJSON(http.MethodGet, "/api/v1/groups", viewerToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected viewer to read groups (200), got %d", rec.Code)
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/users"},
		{http.MethodGet, "/api/v1/audit"},
		{http.MethodPost, "/api/v1/groups"},
	} {
		if rec := doJSON(tc.method, tc.path, viewerToken, map[string]string{"name": "x"}); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for viewer %s %s, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// Logout immediately revokes viewer token.
	if rec := doJSON(http.MethodPost, "/api/v1/auth/logout", viewerToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("logout failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(http.MethodGet, "/api/v1/groups", viewerToken, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", rec.Code)
	}

	// Second admin demoting/deleting works, and deleting original admin is allowed once promoted.
	secondAdminRec := doJSON(http.MethodPut, "/api/v1/users/"+createdViewer.ID, adminToken, map[string]string{"role": "admin"})
	if secondAdminRec.Code != http.StatusOK {
		t.Fatalf("promote failed: %d %s", secondAdminRec.Code, secondAdminRec.Body.String())
	}
	if rec := doJSON(http.MethodDelete, "/api/v1/users/"+createdViewer.ID, adminToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete second admin failed: %d %s", rec.Code, rec.Body.String())
	}
	// Verify last admin cannot be deleted via store directly either.
	if err := st.DeleteUser(context.Background(), "admin"); err == nil {
		t.Fatal("expected last admin deletion to fail")
	}
}
