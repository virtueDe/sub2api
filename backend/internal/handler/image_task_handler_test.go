package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/imagetiming"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type asyncImageMemoryStore struct {
	mu    sync.RWMutex
	tasks map[string]*service.ImageTaskRecord
}

func TestAsyncImageFailureUsesGatewayAttribution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, errorType, message, code, phase, owner, source string
		status, upstreamStatus                               int
		businessLimited                                      bool
	}{
		{name: "local billing", status: 503, errorType: "billing_service_error", message: "Billing service temporarily unavailable. Please retry later.", phase: "internal", owner: "platform", source: "gateway"},
		{name: "local internal", status: 500, errorType: "api_error", message: "internal error", phase: "internal", owner: "platform", source: "gateway"},
		{name: "balance", status: 403, errorType: "billing_error", message: "Insufficient account balance", phase: "request", owner: "client", source: "client_request", businessLimited: true},
		{name: "quota", status: 429, errorType: "rate_limit_exceeded", message: "Daily usage quota exhausted for this platform", phase: "request", owner: "client", source: "client_request", businessLimited: true},
		{name: "upstream type", status: 503, errorType: "upstream_error", message: "upstream unavailable", phase: "upstream", owner: "provider", source: "upstream_http"},
		{name: "upstream context", status: 503, errorType: "api_error", message: "unavailable", upstreamStatus: 503, phase: "upstream", owner: "provider", source: "upstream_http"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &ingressRejectOpsRepo{}
			ops := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			h := &AsyncImageHandler{ops: ops}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx := context.WithValue(context.Background(), ctxkey.RequestID, "async-ingress-id")
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", nil).WithContext(ctx)
			if tc.upstreamStatus > 0 {
				c.Set(service.OpsUpstreamStatusCodeKey, tc.upstreamStatus)
			}
			body, err := json.Marshal(map[string]string{"type": tc.errorType, "message": tc.message, "code": tc.code})
			require.NoError(t, err)
			h.recordAsyncFailure("imgtask_test", service.PlatformOpenAI, c, tc.status, body)
			require.Len(t, repo.entries, 1)
			entry := repo.entries[0]
			require.Equal(t, tc.phase, entry.ErrorPhase)
			require.Equal(t, tc.owner, entry.ErrorOwner)
			require.Equal(t, tc.source, entry.ErrorSource)
			require.Equal(t, tc.businessLimited, entry.IsBusinessLimited)
			require.Equal(t, "async-ingress-id", entry.RequestID)
			require.Contains(t, entry.ErrorMessage, "[task_id=imgtask_test]")
			if tc.upstreamStatus > 0 {
				require.NotNil(t, entry.UpstreamStatusCode)
				require.Equal(t, tc.upstreamStatus, *entry.UpstreamStatusCode)
			}
		})
	}
}

func TestAsyncImageOffloadFailureIsRecordedWithSpecificCause(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &ingressRejectOpsRepo{}
	ops := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	client := &http.Client{Transport: asyncImageRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ETIMEDOUT}
	})}
	uploader := service.NewImageResultUploader(&asyncImageFailureStorage{}, "images/", 0, client)
	tasks := service.NewImageTaskServiceWithUploader(store, uploader, time.Hour, time.Minute)
	owner := service.ImageTaskOwner{UserID: 7, APIKeyID: 9}
	task, err := tasks.Create(context.Background(), owner)
	require.NoError(t, err)

	h := &AsyncImageHandler{tasks: tasks, ops: ops}
	h.execute = func(_ string, c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"data": []gin.H{{"url": "https://images.example.test/generated.png?X-Amz-Signature=private-signature"}}})
	}
	logCore, offloadLogs := observer.New(zap.ErrorLevel)
	logContext := logger.IntoContext(context.Background(), zap.New(logCore))
	request, _ := gin.CreateTestContext(httptest.NewRecorder())
	request.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(`{"model":"gpt-image-1","prompt":"cat"}`)).WithContext(logContext)
	groupID := int64(3)
	request.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		ID: 9, UserID: 7, GroupID: &groupID,
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI},
	})
	request.Set(opsRequestTypeKey, int16(service.RequestTypeImageSync))
	request.Set(opsAccountIDKey, int64(55))
	request.Set(opsModelKey, "gpt-image-1")
	taskCtx, recorder, cancel, err := newAsyncImageContext(request, []byte(`{"model":"gpt-image-1","prompt":"cat"}`), time.Minute)
	require.NoError(t, err)
	h.run(task.ID, service.PlatformOpenAI, taskCtx, recorder, cancel)

	require.Len(t, repo.entries, 1)
	entry := repo.entries[0]
	require.NotNil(t, entry.UserID)
	require.Equal(t, int64(7), *entry.UserID)
	require.NotNil(t, entry.APIKeyID)
	require.Equal(t, int64(9), *entry.APIKeyID)
	require.NotNil(t, entry.AccountID)
	require.Equal(t, int64(55), *entry.AccountID)
	require.NotNil(t, entry.RequestType)
	require.Equal(t, int16(service.RequestTypeImageAsync), *entry.RequestType)
	require.Equal(t, "internal", entry.ErrorPhase)
	require.Equal(t, "platform", entry.ErrorOwner)
	require.Equal(t, "gateway", entry.ErrorSource)
	require.Equal(t, "P1", entry.Severity)
	require.Contains(t, entry.ErrorMessage, "image 0")
	require.Contains(t, entry.ErrorMessage, "download")
	require.Contains(t, entry.ErrorMessage, "timed out")
	require.Contains(t, entry.ErrorMessage, "[task_id="+task.ID+"]")
	require.NotContains(t, entry.ErrorMessage, "private-signature")
	require.NotContains(t, entry.ErrorBody, "private-signature")
	require.Len(t, offloadLogs.FilterMessage("image_task.offload_failed").All(), 1)
	require.NotContains(t, offloadLogs.FilterMessage("image_task.offload_failed").All()[0].ContextMap()["error"], "private-signature")
	failedTask, err := tasks.Get(context.Background(), owner, task.ID)
	require.NoError(t, err)
	require.Equal(t, service.ImageTaskStatusFailed, failedTask.Status)
	require.Equal(t, http.StatusBadGateway, failedTask.HTTPStatus)
	_, err = tasks.Get(context.Background(), service.ImageTaskOwner{UserID: 8, APIKeyID: owner.APIKeyID}, task.ID)
	require.ErrorIs(t, err, service.ErrImageTaskNotFound)
}

type asyncImageRoundTripFunc func(*http.Request) (*http.Response, error)

func (f asyncImageRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type asyncImageFailureStorage struct{}

func (*asyncImageFailureStorage) Save(context.Context, string, string, []byte) (string, error) {
	return "", errors.New("unexpected object storage call")
}

func TestAsyncGeminiValidationPreservesErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &AsyncImageHandler{openAI: &OpenAIGatewayHandler{gatewayService: &service.OpenAIGatewayService{}}}
	for _, tc := range []struct{ name, body, want string }{
		{"unknown model", `{"model":"unknown","prompt":"draw a tree"}`, "images endpoint requires an image model"},
		{"invalid JSON", `{"model":`, "failed to parse request body"},
		{"invalid count", `{"model":"gemini-3-pro-image-preview","prompt":"tree","n":0}`, "n must be greater than 0"},
		{"missing prompt", `{"model":"gemini-3-pro-image-preview"}`, "prompt is required"},
		{"banana", `{"model":"gemini-nano-banana-2.1","prompt":"draw a tree"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(tc.body))
			c.Request.Header.Set("Content-Type", "application/json")
			err := h.validateRequest(c, service.PlatformGemini, []byte(tc.body))
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func (s *asyncImageMemoryStore) Save(_ context.Context, task *service.ImageTaskRecord, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	copy := *task
	copy.Result = append(json.RawMessage(nil), task.Result...)
	copy.Error = append(json.RawMessage(nil), task.Error...)
	s.tasks[task.ID] = &copy
	return nil
}

func (s *asyncImageMemoryStore) CompareAndSwap(_ context.Context, before, after *service.ImageTaskRecord, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !reflect.DeepEqual(s.tasks[before.ID], before) {
		return false, nil
	}
	next := *after
	next.Result = append(json.RawMessage(nil), after.Result...)
	next.Error = append(json.RawMessage(nil), after.Error...)
	s.tasks[before.ID] = &next
	return true, nil
}

func (s *asyncImageMemoryStore) Get(_ context.Context, id string) (*service.ImageTaskRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	task := s.tasks[id]
	if task == nil {
		return nil, service.ErrImageTaskNotFound
	}
	copy := *task
	copy.Result = append(json.RawMessage(nil), task.Result...)
	copy.Error = append(json.RawMessage(nil), task.Error...)
	return &copy, nil
}

func TestAsyncImageHandlerSubmitAndPoll(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithUploader(store, nil, time.Hour, time.Minute)
	release := make(chan struct{})
	h := &AsyncImageHandler{tasks: tasks}
	h.execute = func(_ string, c *gin.Context) {
		<-release
		c.JSON(http.StatusOK, gin.H{"created": 123, "data": []gin.H{{"url": "https://example.test/image.png"}}})
	}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		groupID := int64(3)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
			ID:      9,
			UserID:  7,
			GroupID: &groupID,
			Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true},
		})
		c.Next()
	})
	router.POST("/v1/images/generations/async", h.Submit)
	router.GET("/v1/images/tasks/:task_id", h.Get)

	core, timingLogs := observer.New(zap.InfoLevel)
	logCtx := logger.IntoContext(context.Background(), zap.New(core).With(zap.String("client_request_id", "async-client-1")))
	requestCtx, cancelRequest := context.WithCancel(logCtx)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(`{"model":"gpt-image-1","prompt":"cat"}`)).WithContext(requestCtx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.Equal(t, "3", w.Header().Get("Retry-After"))

	var accepted struct {
		TaskID  string `json:"task_id"`
		Status  string `json:"status"`
		PollURL string `json:"poll_url"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
	require.Equal(t, service.ImageTaskStatusProcessing, accepted.Status)
	require.Equal(t, "/v1/images/tasks/"+accepted.TaskID, accepted.PollURL)
	require.Equal(t, accepted.PollURL, w.Header().Get("Location"))

	// The detached background request must survive completion of/cancellation
	// from the short submission request.
	cancelRequest()
	close(release)
	require.Eventually(t, func() bool {
		got, err := tasks.Get(context.Background(), service.ImageTaskOwner{UserID: 7, APIKeyID: 9}, accepted.TaskID)
		return err == nil && got.Status == service.ImageTaskStatusCompleted
	}, time.Second, 10*time.Millisecond)

	require.Eventually(t, func() bool {
		return timingLogs.FilterMessage("image.timing").FilterField(zap.String("stage", "task_finalize")).Len() == 1
	}, time.Second, time.Millisecond)
	finalized := timingLogs.FilterMessage("image.timing").FilterField(zap.String("stage", "task_finalize")).All()[0].ContextMap()
	require.Equal(t, "async-client-1", finalized["client_request_id"])
	require.Equal(t, accepted.TaskID, finalized["task_id"])
	require.Equal(t, "completed", finalized["task_status"])

	pollReq := httptest.NewRequest(http.MethodGet, accepted.PollURL, nil)
	pollWriter := httptest.NewRecorder()
	router.ServeHTTP(pollWriter, pollReq)
	require.Equal(t, http.StatusOK, pollWriter.Code)
	require.Equal(t, "no-store", pollWriter.Header().Get("Cache-Control"))
	require.Empty(t, pollWriter.Header().Get("Retry-After"))
	require.Contains(t, pollWriter.Body.String(), "https://example.test/image.png")
}

func TestNewAsyncImageContextMarksTaskExecution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits/async", strings.NewReader(`{"prompt":"edit"}`))

	taskCtx, _, cancel, err := newAsyncImageContext(c, []byte(`{"prompt":"edit"}`), time.Minute)
	require.NoError(t, err)
	defer cancel()

	require.True(t, service.IsAsyncImageTaskExecution(taskCtx.Request.Context()))
	require.Equal(t, "/v1/images/edits", taskCtx.Request.URL.Path)
}

func TestAsyncImageHandlerTimingReportsExecutionFailures(t *testing.T) {
	for _, scenario := range []string{"panic", "invalid_json", "upstream_error", "timeout"} {
		t.Run(scenario, func(t *testing.T) {
			store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
			tasks := service.NewImageTaskServiceWithUploader(store, nil, time.Hour, time.Minute)
			task, err := tasks.Create(context.Background(), service.ImageTaskOwner{UserID: 1, APIKeyID: 1})
			require.NoError(t, err)
			core, logs := observer.New(zap.InfoLevel)
			ctx, cancel := context.WithCancel(imagetiming.Enable(logger.IntoContext(context.Background(), zap.New(core))))
			defer cancel()
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil).WithContext(ctx)
			h := &AsyncImageHandler{tasks: tasks, execute: func(_ string, c *gin.Context) {
				switch scenario {
				case "panic":
					panic("test panic")
				case "invalid_json":
					c.Data(200, "application/json", []byte("invalid"))
				case "upstream_error":
					c.JSON(502, gin.H{"error": gin.H{"message": "upstream failed"}})
				case "timeout":
					cancel()
				}
			}}
			h.run(task.ID, service.PlatformOpenAI, c, recorder, cancel)
			entries := logs.FilterMessage("image.timing").FilterField(zap.String("stage", "async_task")).All()
			require.Len(t, entries, 1)
			require.Equal(t, "error", entries[0].ContextMap()["outcome"])
			require.Equal(t, "failed", entries[0].ContextMap()["task_status"])
		})
	}
}

// The background task runs after Submit has released the ingress reservation;
// it must still read its body and buffer under the shared budget, then return
// every byte it held.
func TestAsyncImageHandlerTaskUsesOwnBodyReservation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const budgetLimit = 1 << 20
	budget := pkghttputil.NewBodyMemoryBudget(budgetLimit)
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithUploader(store, nil, time.Hour, time.Minute)
	requestBody := `{"model":"gpt-image-1","prompt":"cat"}`
	submitted := make(chan struct{})
	h := &AsyncImageHandler{tasks: tasks}
	h.execute = func(_ string, c *gin.Context) {
		<-submitted
		body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil || string(body) != requestBody {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"message": "read body failed"}})
			return
		}
		if err := pkghttputil.ReserveRequestBodyMemory(c.Request.Context(), 4096); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"message": err.Error()}})
			return
		}
		c.JSON(http.StatusOK, gin.H{"created": 123, "data": []gin.H{{"url": "https://example.test/image.png"}}})
	}

	router := gin.New()
	router.Use(middleware2.RequestBodyLimit(1<<20, budget))
	router.Use(func(c *gin.Context) {
		groupID := int64(3)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
			ID:      9,
			UserID:  7,
			GroupID: &groupID,
			Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true},
		})
		c.Next()
	})
	router.POST("/v1/images/generations/async", h.Submit)

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(requestBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code)
	var accepted struct {
		TaskID string `json:"task_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
	close(submitted) // Submit and its ingress release have completed.

	owner := service.ImageTaskOwner{UserID: 7, APIKeyID: 9}
	require.Eventually(t, func() bool {
		got, err := tasks.Get(context.Background(), owner, accepted.TaskID)
		return err == nil && got.Status != service.ImageTaskStatusProcessing
	}, time.Second, 10*time.Millisecond)
	got, err := tasks.Get(context.Background(), owner, accepted.TaskID)
	require.NoError(t, err)
	require.Equal(t, service.ImageTaskStatusCompleted, got.Status, "task error: %s", string(got.Error))

	require.Eventually(t, func() bool {
		ctx, release := pkghttputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		defer release()
		return pkghttputil.ReserveRequestBodyMemory(ctx, budgetLimit) == nil
	}, time.Second, 10*time.Millisecond, "task must release its reservation")
}

// The retained body is charged before a task is created, so exhaustion is
// reported as retryable overload instead of an accepted task that cannot run.
// A body the request already holds moves to the task instead of being charged
// twice.
func TestAsyncImageHandlerSubmitRejectsWhenBodyCannotBeRetained(t *testing.T) {
	requestBody := `{"model":"gpt-image-1","prompt":"cat"}`
	for _, tt := range []struct {
		name          string
		chargeRequest bool
		want          int
	}{
		{name: "budget held by other requests", want: http.StatusServiceUnavailable},
		{name: "body already charged to the request", chargeRequest: true, want: http.StatusAccepted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
			tasks := service.NewImageTaskServiceWithUploader(store, nil, time.Hour, time.Minute)
			h := &AsyncImageHandler{tasks: tasks}
			ran := make(chan struct{})
			h.execute = func(_ string, c *gin.Context) {
				if !tt.chargeRequest {
					t.Error("task must not run")
				}
				close(ran)
			}

			retainedBody := make([]byte, len(requestBody), len(requestBody)+32)
			copy(retainedBody, requestBody)
			budget := pkghttputil.NewBodyMemoryBudget(int64(cap(retainedBody)))
			router := gin.New()
			router.Use(func(c *gin.Context) {
				groupID := int64(3)
				c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
					ID:      9,
					UserID:  7,
					GroupID: &groupID,
					Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true},
				})
				ctx, release := pkghttputil.WithRequestBodyMemoryBudget(c.Request.Context(), budget)
				defer release()
				c.Request = c.Request.WithContext(ctx)
				c.Request.Body = pkghttputil.NewPrereadBody(retainedBody)
				if tt.chargeRequest {
					require.NoError(t, pkghttputil.ReserveRequestBodyMemory(ctx, int64(cap(retainedBody))))
				} else {
					// Another in-flight request holds all remaining capacity.
					other, releaseOther := pkghttputil.WithRequestBodyMemoryBudget(context.Background(), budget)
					defer releaseOther()
					require.NoError(t, pkghttputil.ReserveRequestBodyMemory(other, int64(cap(retainedBody))))
				}
				c.Next()
			})
			router.POST("/v1/images/generations/async", h.Submit)

			req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(requestBody))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, tt.want, w.Code)
			if !tt.chargeRequest {
				require.Equal(t, "1", w.Header().Get("Retry-After"))
				require.Empty(t, store.tasks)
				return
			}
			select {
			case <-ran:
			case <-time.After(time.Second):
				t.Fatal("accepted task did not run")
			}
			require.Eventually(t, func() bool {
				ctx, release := pkghttputil.WithRequestBodyMemoryBudget(context.Background(), budget)
				defer release()
				return pkghttputil.ReserveRequestBodyMemory(ctx, int64(cap(retainedBody))) == nil
			}, time.Second, 10*time.Millisecond, "task must release the body it took over")
		})
	}
}

// When object storage is not configured the feature is fully disabled: the
// endpoints must return 404 without creating a task or writing to Redis.
func TestAsyncImageHandlerDisabledReturns404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithOptions(store, time.Hour, time.Minute) // enabled == false
	h := &AsyncImageHandler{tasks: tasks}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		groupID := int64(3)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
			ID:      9,
			UserID:  7,
			GroupID: &groupID,
			Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true},
		})
		c.Next()
	})
	router.POST("/v1/images/generations/async", h.Submit)
	router.GET("/v1/images/tasks/:task_id", h.Get)

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(`{"model":"gpt-image-1","prompt":"cat"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Contains(t, w.Body.String(), "not enabled")

	pollReq := httptest.NewRequest(http.MethodGet, "/v1/images/tasks/imgtask_missing", nil)
	pollWriter := httptest.NewRecorder()
	router.ServeHTTP(pollWriter, pollReq)
	require.Equal(t, http.StatusNotFound, pollWriter.Code)

	// No task was created / persisted.
	require.Empty(t, store.tasks)
}
