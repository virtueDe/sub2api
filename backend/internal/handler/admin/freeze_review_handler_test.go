package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestFreezeReviewRequiresFullAdminAccess(t *testing.T) {
	handler := &FreezeReviewHandler{}
	for _, test := range []struct {
		name       string
		role       string
		restricted bool
		status     int
	}{
		{name: "admin", role: service.RoleAdmin, status: http.StatusNoContent},
		{name: "user", role: service.RoleUser, status: http.StatusForbidden},
		{name: "restricted key", role: service.RoleAdmin, restricted: true, status: http.StatusForbidden},
		{name: "missing role", status: http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			router := gin.New()
			router.Use(func(c *gin.Context) {
				if test.role != "" {
					c.Set(string(middleware.ContextKeyUserRole), test.role)
				}
				if test.restricted {
					c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), &adminaccess.Principal{}))
				}
			})
			noContent := func(c *gin.Context) { c.Status(http.StatusNoContent) }
			router.POST("/freeze-review/:id/release", handler.RequireAdmin, noContent)
			router.POST("/freeze-review/batch-release", handler.RequireAdmin, noContent)
			for _, path := range []string{"/freeze-review/1/release", "/freeze-review/batch-release"} {
				recorder := httptest.NewRecorder()
				router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, nil))
				require.Equal(t, test.status, recorder.Code)
			}
		})
	}
}
