//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestDedicatedLineAdminOnly(t *testing.T) {
	h := &DedicatedLineHandler{}
	for _, tc := range []struct {
		role       string
		restricted bool
		want       int
	}{
		{service.RoleUser, false, 403}, {service.RoleAdmin, true, 403}, {service.RoleAdmin, false, 204},
	} {
		router := gin.New()
		router.GET("/admin", func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyUserRole), tc.role)
			if tc.restricted {
				c.Request = c.Request.WithContext(adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{}))
			}
		}, h.RequireAdmin, func(c *gin.Context) { c.Status(http.StatusNoContent) })
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin", nil))
		require.Equal(t, tc.want, w.Code)
	}
}

func TestDedicatedLineRejectsAnonymousAndInvalidActions(t *testing.T) {
	h := &DedicatedLineHandler{}
	router := gin.New()
	router.GET("/line", h.Mine)
	router.POST("/transfer", h.Transfer)
	router.POST("/admin/:id", func(c *gin.Context) { c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 5}) }, h.Resolve)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/line?user_id=1", 401}, {"POST", "/transfer", 401}, {"POST", "/admin/1", 400}, {"POST", "/admin/0", 400},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"action":"release"}`)))
		require.Equal(t, tc.want, w.Code)
	}
}
