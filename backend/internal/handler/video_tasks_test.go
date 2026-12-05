package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type videoTaskListFilterRecorder struct {
	service.VideoTaskRepository
	filter service.VideoTaskFilter
}

func (r *videoTaskListFilterRecorder) List(_ context.Context, filter service.VideoTaskFilter) ([]service.VideoTask, int64, error) {
	r.filter = filter
	return []service.VideoTask{}, 0, nil
}

func TestVideoTaskListEmailFilterIsAdminOnly(t *testing.T) {
	for _, admin := range []bool{true, false} {
		name := "user"
		if admin {
			name = "admin"
		}
		t.Run(name, func(t *testing.T) {
			repo := &videoTaskListFilterRecorder{}
			h := &OpenAIGatewayHandler{videoTasks: repo}
			out := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(out)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 42})
			c.Request = httptest.NewRequest(http.MethodGet, "/video-tasks?user_email=%20Example.COM%20&status=succeeded", nil)

			h.VideoTaskList(admin)(c)

			require.Equal(t, http.StatusOK, out.Code)
			require.Equal(t, service.VideoTaskSucceeded, repo.filter.Status)
			if admin {
				require.Nil(t, repo.filter.UserID)
				require.Equal(t, "Example.COM", repo.filter.UserEmail)
			} else {
				require.NotNil(t, repo.filter.UserID)
				require.EqualValues(t, 42, *repo.filter.UserID)
				require.Empty(t, repo.filter.UserEmail)
			}
		})
	}
}
