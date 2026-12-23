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
	"github.com/shopspring/decimal"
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
	router.GET("/bills", h.MyBills)
	router.POST("/transfer", h.Transfer)
	router.POST("/admin/:id", func(c *gin.Context) { c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 5}) }, h.Resolve)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/line?user_id=1", 401}, {"POST", "/transfer", 401}, {"POST", "/admin/1", 400}, {"POST", "/admin/0", 400},
		{"GET", "/bills?line_id=1&revision=1", 401},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"action":"release"}`)))
		require.Equal(t, tc.want, w.Code)
	}
}

type userBillTestRepo struct {
	service.DedicatedLineRepository
	userID int64
	query  service.UserRunpayBillQuery
}

func (*userBillTestRepo) Due(context.Context) ([]int64, error) { return nil, nil }
func (*userBillTestRepo) DueRunpayBillNotifications(context.Context) ([]service.DedicatedLineBill, error) {
	return nil, nil
}
func (*userBillTestRepo) DueTransferNotifications(context.Context) ([]service.LineTransfer, error) {
	return nil, nil
}
func (r *userBillTestRepo) ListUserRunpayBills(_ context.Context, userID int64, q service.UserRunpayBillQuery) (service.UserRunpayBillPage, error) {
	r.userID, r.query = userID, q
	return service.UserRunpayBillPage{
		Items: []service.UserRunpayBill{{ID: 9, Amount: decimal.RequireFromString("0.12345678"), Status: q.Status}},
		Total: 1, Page: q.Page, PageSize: q.PageSize,
	}, nil
}

func TestDedicatedLineMyBills(t *testing.T) {
	repo := &userBillTestRepo{}
	lines := service.ProvideDedicatedLineService(repo, nil, nil, &service.EmailService{}, nil)
	t.Cleanup(lines.Stop)
	router := gin.New()
	router.GET("/bills", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 17})
	}, NewDedicatedLineHandler(lines).MyBills)
	get := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/bills?"+query, nil))
		return w
	}
	for _, query := range []string{
		"line_id=2", "revision=1", "line_id=2&revision=x", "line_id=2&revision=1&anchor_bill_id=5",
		"line_id=2&revision=1&status=all", "line_id=2&revision=1&page=0", "line_id=2&revision=1&page_size=101",
	} {
		require.Equal(t, http.StatusBadRequest, get(query).Code, query)
	}
	require.Zero(t, repo.userID)
	w := get("line_id=2&revision=7&user_id=99")
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.EqualValues(t, 17, repo.userID)
	require.Equal(t, service.UserRunpayBillQuery{LineID: 2, Revision: 7, Status: "unpaid", Page: 1, PageSize: 20}, repo.query)
	require.Contains(t, w.Body.String(), `"amount":"0.12345678"`)
	for _, hidden := range []string{"cost_price", "sale_price", "used_units", "settled_by", "user_id", "key_digest", "balance"} {
		require.NotContains(t, w.Body.String(), hidden)
	}
	w = get("line_id=2&anchor_bill_id=5&status=paid&page=2&page_size=10")
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, service.UserRunpayBillQuery{LineID: 2, AnchorBillID: 5, Status: "paid", Page: 2, PageSize: 10}, repo.query)
}
