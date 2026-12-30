package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/imagetiming"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

const (
	ImageTaskStatusProcessing = "processing"
	ImageTaskStatusCompleted  = "completed"
	ImageTaskStatusFailed     = "failed"

	defaultImageTaskTTL              = 24 * time.Hour
	defaultImageTaskExecutionTimeout = 30 * time.Minute
)

var (
	ErrImageTaskNotFound    = infraerrors.New(http.StatusNotFound, "IMAGE_TASK_NOT_FOUND", "image task not found")
	ErrImageTaskForbidden   = infraerrors.New(http.StatusForbidden, "IMAGE_TASK_FORBIDDEN", "image task does not belong to this API key")
	ErrImageTaskUnavailable = infraerrors.New(http.StatusServiceUnavailable, "IMAGE_TASK_UNAVAILABLE", "image task storage is unavailable")
)

// ImageTaskRecord is the private Redis representation of an asynchronous image
// request. Ownership fields are intentionally omitted from the public view.
type ImageTaskRecord struct {
	ExecutionUntil int64 `json:"execution_until,omitempty"`
	// An upload claim is private. A reader sees processing until its owner
	// publishes a terminal record. Never re-upload after a lost response.
	UploadClaim string              `json:"upload_claim,omitempty"`
	UploadUntil int64               `json:"upload_until,omitempty"`
	ID          string              `json:"id"`
	UserID      int64               `json:"user_id"`
	APIKeyID    int64               `json:"api_key_id"`
	Status      string              `json:"status"`
	HTTPStatus  int                 `json:"http_status,omitempty"`
	Result      json.RawMessage     `json:"result,omitempty"`
	ResultRef   *imageTaskResultRef `json:"result_ref,omitempty"`
	Error       json.RawMessage     `json:"error,omitempty"`
	CreatedAt   int64               `json:"created_at"`
	CompletedAt *int64              `json:"completed_at,omitempty"`
	ExpiresAt   int64               `json:"expires_at"`
}

// ImageTask is the API-safe task representation returned to callers.
type ImageTask struct {
	ID          string          `json:"id"`
	TaskID      string          `json:"task_id"`
	Object      string          `json:"object"`
	Status      string          `json:"status"`
	HTTPStatus  int             `json:"http_status,omitempty"`
	ImageURL    string          `json:"image_url,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	Error       json.RawMessage `json:"error,omitempty"`
	CreatedAt   int64           `json:"created_at"`
	CompletedAt *int64          `json:"completed_at,omitempty"`
	ExpiresAt   int64           `json:"expires_at"`
}

type ImageTaskOwner struct {
	UserID   int64
	APIKeyID int64
}

// ImageTaskCompletionFailure describes a generation response that could not be
// finalized for the caller, such as an image that could not be offloaded.
type ImageTaskCompletionFailure struct {
	StatusCode int
	Error      json.RawMessage
}

type ImageTaskStore interface {
	// CompareAndSwap must not recreate an expired record. A zero ttl
	// preserves the existing retention during the upload claim.
	CompareAndSwap(ctx context.Context, before, after *ImageTaskRecord, ttl time.Duration) (bool, error)
	Save(ctx context.Context, task *ImageTaskRecord, ttl time.Duration) error
	Get(ctx context.Context, id string) (*ImageTaskRecord, error)
}

// Only a store that can atomically enforce a memory ceiling may take over
// a failed private write. A lost CAS is final, just like a normal publish.
type imageTaskFallbackStore interface {
	CompareAndSwapFallback(context.Context, *ImageTaskRecord, *ImageTaskRecord, time.Duration) (bool, error)
}

// ImageStorageResolver reports the currently effective object-storage binding.
// It exists so the async image feature can be switched on and off from the admin
// UI without a restart: the wiring below is fixed at startup, but the answer to
// "is object storage configured right now" is re-read (and cached) per call.
type ImageStorageResolver func() (uploader *ImageResultUploader, enabled bool)

type ImageTaskService struct {
	store            ImageTaskStore
	results          *privateTaskResults
	uploader         *ImageResultUploader
	enabled          bool
	resolve          ImageStorageResolver
	ttl              time.Duration
	resultTTL        time.Duration
	executionTimeout time.Duration
}

func NewImageTaskService(store ImageTaskStore) *ImageTaskService {
	return NewImageTaskServiceWithOptions(store, defaultImageTaskTTL, defaultImageTaskExecutionTimeout)
}

func NewImageTaskServiceWithOptions(store ImageTaskStore, ttl, executionTimeout time.Duration) *ImageTaskService {
	return NewImageTaskServiceWithResultTTL(store, ttl, executionTimeout, ttl)
}

func NewImageTaskServiceWithResultTTL(store ImageTaskStore, ttl, executionTimeout, resultTTL time.Duration) *ImageTaskService {
	if ttl <= 0 {
		ttl = defaultImageTaskTTL
	}
	if resultTTL <= 0 {
		resultTTL = defaultImageTaskTTL
	}
	if executionTimeout <= 0 {
		executionTimeout = defaultImageTaskExecutionTimeout
	}
	return &ImageTaskService{store: store, ttl: ttl, resultTTL: resultTTL, executionTimeout: executionTimeout}
}

// NewImageTaskServiceWithUploader 构造一个已启用的图片任务服务：结果会先经 uploader
// 转存到对象存储再落 Redis。uploader 为 nil 时不做转存（仅用于测试）。
func NewImageTaskServiceWithUploader(store ImageTaskStore, uploader *ImageResultUploader, ttl, executionTimeout time.Duration) *ImageTaskService {
	s := NewImageTaskServiceWithOptions(store, ttl, executionTimeout)
	s.uploader = uploader
	s.enabled = true
	return s
}

// NewImageTaskServiceWithResolver 构造一个由 resolver 决定启用状态的服务：
// 开关与凭证来自后台设置，保存后立即生效，无需重启。
func NewImageTaskServiceWithResolver(store ImageTaskStore, resolve ImageStorageResolver, ttl, executionTimeout time.Duration) *ImageTaskService {
	s := NewImageTaskServiceWithOptions(store, ttl, executionTimeout)
	s.resolve = resolve
	return s
}

func NewImageTaskServiceWithResolverAndResultTTL(store ImageTaskStore, resolve ImageStorageResolver, ttl, executionTimeout, resultTTL time.Duration) *ImageTaskService {
	s := NewImageTaskServiceWithResultTTL(store, ttl, executionTimeout, resultTTL)
	s.resolve = resolve
	return s
}

// current 返回当前生效的 uploader 与启用状态。
// 注入了 resolver 时以 resolver 为准（后台设置可热切换），否则回落到构造时固定的值。
func (s *ImageTaskService) current() (*ImageResultUploader, bool) {
	if s == nil {
		return nil, false
	}
	if s.resolve != nil {
		return s.resolve()
	}
	return s.uploader, s.enabled
}

// Enabled 表示异步图片任务功能是否可用（总开关 + 凭证齐全）。
// 关闭时 handler 直接返回 404，不创建任务、不写 Redis。
func (s *ImageTaskService) Enabled() bool {
	if s == nil || s.store == nil {
		return false
	}
	_, enabled := s.current()
	return enabled
}

// Pollable 表示已创建的任务能否被查询。
// 比 Enabled 弱：只要 store 可用即可，从而在功能被关掉后仍能取回进行中的任务结果。
func (s *ImageTaskService) Pollable() bool {
	return s != nil && s.store != nil
}

func (s *ImageTaskService) ExecutionTimeout() time.Duration {
	if s == nil || s.executionTimeout <= 0 {
		return defaultImageTaskExecutionTimeout
	}
	return s.executionTimeout
}

func (s *ImageTaskService) Create(ctx context.Context, owner ImageTaskOwner) (*ImageTask, error) {
	if s == nil || s.store == nil {
		return nil, ErrImageTaskUnavailable
	}
	now := time.Now().UTC()
	task := &ImageTaskRecord{
		ExecutionUntil: now.Add(s.ExecutionTimeout()).UnixMilli(),
		ID:             "imgtask_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		UserID:         owner.UserID,
		APIKeyID:       owner.APIKeyID,
		Status:         ImageTaskStatusProcessing,
		CreatedAt:      now.Unix(),
		ExpiresAt:      now.Add(s.ttl).Unix(),
	}
	if err := s.store.Save(ctx, task, s.ttl); err != nil {
		return nil, ErrImageTaskUnavailable.WithCause(err)
	}
	return imageTaskToPublic(task), nil
}

func (s *ImageTaskService) Get(ctx context.Context, owner ImageTaskOwner, id string) (*ImageTask, error) {
	if s == nil || s.store == nil {
		return nil, ErrImageTaskUnavailable
	}
	task, err := s.store.Get(ctx, strings.TrimSpace(id))
	if err != nil {
		if errors.Is(err, ErrImageTaskNotFound) {
			return nil, ErrImageTaskNotFound
		}
		return nil, ErrImageTaskUnavailable.WithCause(err)
	}
	if task.UserID != owner.UserID || task.APIKeyID != owner.APIKeyID {
		// Do not reveal whether a random task ID exists for another caller.
		return nil, ErrImageTaskNotFound
	}
	if task.expired() {
		// Time out abandoned work only after verifying ownership. This never
		// authorizes a retry, a refund or a second model execution.
		if err := s.timeout(ctx, task); err != nil {
			return nil, err
		}
		task, err = s.store.Get(ctx, task.ID)
		if err != nil {
			return nil, imageTaskStoreError(err)
		}
		if task.UserID != owner.UserID || task.APIKeyID != owner.APIKeyID {
			return nil, ErrImageTaskNotFound
		}
	}
	// Only resolve private data after the final ownership check, including
	// a concurrent completion that won the timeout race.
	if task.ResultRef != nil {
		data, err := s.results.read(ctx, task)
		if err != nil {
			logger.FromContext(ctx).Warn("image_task.result_read_failed", zap.String("task_id", task.ID), zap.Error(err))
			return nil, ErrImageTaskUnavailable.WithCause(err)
		}
		resolved := *task
		resolved.Result = data
		return imageTaskToPublic(&resolved), nil
	}
	return imageTaskToPublic(task), nil
}

func (task *ImageTaskRecord) expired() bool {
	until := task.ExecutionUntil
	if task.UploadClaim != "" {
		until = task.UploadUntil
	}
	return task.Status == ImageTaskStatusProcessing && until > 0 && time.Now().UnixMilli() >= until
}

func (s *ImageTaskService) timeout(ctx context.Context, task *ImageTaskRecord) error {
	return s.finishFailed(ctx, task, http.StatusGatewayTimeout, imageTaskErrorJSON("timeout_error", "image task timed out"))
}

func (s *ImageTaskService) Complete(ctx context.Context, id string, statusCode int, result json.RawMessage) error {
	_, err := s.CompleteWithOutcome(ctx, id, statusCode, result)
	return err
}

// CompleteWithOutcome finalizes a successful upstream response and reports
// persisted offload failures to the async handler.
func (s *ImageTaskService) CompleteWithOutcome(ctx context.Context, id string, statusCode int, result json.RawMessage) (*ImageTaskCompletionFailure, error) {
	if !json.Valid(result) {
		return nil, s.Fail(ctx, id, http.StatusBadGateway, imageTaskErrorJSON("api_error", "upstream returned a non-JSON image response"))
	}
	task, err := s.pending(ctx, id)
	if err != nil || task == nil {
		return nil, err
	}
	forceTransfer := requiredMediaResultTransfer(ctx)
	if !forceTransfer && imageUpstreamResponsePassthrough(ctx) {
		return s.finishCompleted(ctx, task, statusCode, result)
	}
	uploader, enabled := s.current()
	if s.resolve != nil && (!enabled || uploader == nil) {
		return nil, s.finishFailed(ctx, task, http.StatusServiceUnavailable, imageTaskErrorJSON("api_error", "image storage unavailable"))
	}
	if uploader != nil {
		// Claim before Rewrite so concurrent workers cannot publish the same task.
		claim := *task
		claim.UploadClaim = uuid.NewString()
		uploadCtx, cancel := context.WithTimeout(ctx, s.ExecutionTimeout())
		defer cancel()
		deadline, _ := uploadCtx.Deadline()
		claim.UploadUntil = deadline.UnixMilli()
		ok, err := s.store.CompareAndSwap(ctx, task, &claim, 0)
		if err != nil {
			return nil, imageTaskStoreError(err)
		}
		if !ok {
			return nil, nil
		}
		task = &claim
		storeTiming := imagetiming.Start(uploadCtx, "result_store")
		storeCtx := storeTiming.Context(uploadCtx)
		var rewritten json.RawMessage
		var passthroughItems []bool
		if forceTransfer {
			rewritten, err = uploader.transferImageResult(storeCtx, id, result)
		} else {
			passthroughItems = imageUpstreamResponsePassthroughItems(ctx)
			rewritten, err = uploader.rewrite(storeCtx, id, result, false, passthroughItems)
		}
		storeTiming.End(err)
		if err != nil {
			message := imageTaskOffloadFailureMessage(err)
			taskErr := imageTaskErrorJSON("api_error", message)
			logger.FromContext(ctx).Error("image_task.offload_failed", zap.String("task_id", id), zap.String("error", message))
			failure := &ImageTaskCompletionFailure{StatusCode: http.StatusBadGateway, Error: taskErr}
			return failure, s.finishFailed(ctx, task, failure.StatusCode, taskErr)
		}
		if task.expired() {
			return nil, s.timeout(ctx, task)
		}
		if !hasImageTaskResult(rewritten, passthroughItems) {
			taskErr := imageTaskErrorJSON("api_error", "image storage returned no image")
			return &ImageTaskCompletionFailure{StatusCode: http.StatusBadGateway, Error: taskErr}, s.finishFailed(ctx, task, http.StatusBadGateway, taskErr)
		}
		result = rewritten
	}
	return s.finishCompleted(ctx, task, statusCode, result)
}

func imageTaskStoreError(err error) error {
	if errors.Is(err, ErrImageTaskNotFound) {
		return ErrImageTaskNotFound
	}
	return ErrImageTaskUnavailable.WithCause(err)
}

func (s *ImageTaskService) pending(ctx context.Context, id string) (*ImageTaskRecord, error) {
	if s == nil || s.store == nil {
		return nil, ErrImageTaskUnavailable
	}
	task, err := s.store.Get(ctx, id)
	if err != nil {
		return nil, imageTaskStoreError(err)
	}
	if task.expired() {
		return nil, s.timeout(ctx, task)
	}
	if task.Status != ImageTaskStatusProcessing || task.UploadClaim != "" {
		return nil, nil
	}
	return task, nil
}

func (s *ImageTaskService) Fail(ctx context.Context, id string, statusCode int, taskErr json.RawMessage) error {
	task, err := s.pending(ctx, id)
	if task == nil || err != nil {
		return err
	}
	if !json.Valid(taskErr) {
		taskErr = imageTaskErrorJSON("api_error", "image generation failed")
	}
	return s.finishFailed(ctx, task, statusCode, taskErr)
}

func (s *ImageTaskService) finishFailed(ctx context.Context, task *ImageTaskRecord, statusCode int, taskErr json.RawMessage) error {
	next := *task
	next.Status, next.HTTPStatus, next.Error = ImageTaskStatusFailed, statusCode, taskErr
	_, err := s.publish(ctx, task, &next)
	return err
}

func (s *ImageTaskService) finishCompleted(ctx context.Context, task *ImageTaskRecord, statusCode int, result json.RawMessage) (*ImageTaskCompletionFailure, error) {
	next := *task
	next.Status, next.HTTPStatus, next.Result = ImageTaskStatusCompleted, statusCode, result
	if s.results.shouldWrite(task.ID, result) {
		ref, err := s.results.write(ctx, task, result)
		if task.expired() {
			return nil, s.timeout(ctx, task)
		}
		if err != nil {
			log := logger.FromContext(ctx).With(zap.String("task_id", task.ID), zap.Int("result_bytes", len(result)))
			log.Warn("image_task.result_write_failed", zap.Error(err))
			if store, ok := s.store.(imageTaskFallbackStore); ok {
				changed, fallbackErr := s.publishWith(ctx, task, &next, store.CompareAndSwapFallback)
				if fallbackErr == nil {
					if changed {
						log.Warn("image_task.result_fallback_saved")
					}
					return nil, nil
				}
				log.Error("image_task.result_fallback_failed", zap.Error(fallbackErr))
				if task.expired() {
					return nil, s.timeout(ctx, task)
				}
			}
			// A failed/indeterminate fallback must never replace a concurrent
			// completion. Publish only a small failure against the original claim.
			next.Status, next.HTTPStatus, next.Result = ImageTaskStatusFailed, http.StatusServiceUnavailable, nil
			next.Error = imageTaskErrorJSON("api_error", "image task result storage unavailable")
			changed, err := s.publish(ctx, task, &next)
			if err != nil || !changed {
				return nil, err
			}
			return &ImageTaskCompletionFailure{StatusCode: next.HTTPStatus, Error: next.Error}, nil
		}
		next.Result, next.ResultRef = nil, ref
	}
	_, err := s.publish(ctx, task, &next)
	return nil, err
}

func (s *ImageTaskService) publish(ctx context.Context, task, next *ImageTaskRecord) (bool, error) {
	changed, err := s.publishWith(ctx, task, next, s.store.CompareAndSwap)
	if err != nil {
		return false, imageTaskStoreError(err)
	}
	return changed, nil
}

func (s *ImageTaskService) publishWith(ctx context.Context, task, next *ImageTaskRecord,
	cas func(context.Context, *ImageTaskRecord, *ImageTaskRecord, time.Duration) (bool, error),
) (changed bool, timingErr error) {
	phase := imagetiming.Start(ctx, "task_finalize", zap.String("task_id", task.ID), zap.String("task_status", next.Status), zap.Int("http_status", next.HTTPStatus))
	defer func() {
		phase.End(timingErr)
		recordImageTaskTimingOutcome(ctx, next.Status, next.HTTPStatus, timingErr)
	}()
	now := time.Now().UTC()
	completedAt := now.Unix()
	next.UploadClaim, next.UploadUntil, next.ExecutionUntil = "", 0, 0
	next.CompletedAt = &completedAt
	next.ExpiresAt = now.Add(s.resultTTL).Unix()
	return cas(ctx, task, next, s.resultTTL)
}

func imageTaskToPublic(task *ImageTaskRecord) *ImageTask {
	if task == nil {
		return nil
	}
	return &ImageTask{
		ID:          task.ID,
		TaskID:      task.ID,
		Object:      "image.generation.task",
		Status:      task.Status,
		HTTPStatus:  task.HTTPStatus,
		ImageURL:    firstImageTaskURL(task.Result),
		Result:      task.Result,
		Error:       task.Error,
		CreatedAt:   task.CreatedAt,
		CompletedAt: task.CompletedAt,
		ExpiresAt:   task.ExpiresAt,
	}
}

func hasImageTaskResult(result json.RawMessage, passthroughItems []bool) bool {
	var response struct {
		Data []struct {
			URL     string `json:"url"`
			FileURI string `json:"file_uri"`
			FileUri string `json:"fileUri"`
			B64JSON string `json:"b64_json"`
		} `json:"data"`
	}
	if json.Unmarshal(result, &response) != nil {
		return false
	}
	for i, item := range response.Data {
		if firstNonEmptyString(item.URL, item.FileURI, item.FileUri) != "" {
			return true
		}
		// Gemini may return an inline image while later items are offloaded.
		if i < len(passthroughItems) && passthroughItems[i] && strings.TrimSpace(item.B64JSON) != "" {
			return true
		}
	}
	return false
}

func firstImageTaskURL(result json.RawMessage) string {
	if len(result) == 0 || !json.Valid(result) {
		return ""
	}
	var response struct {
		Data []struct {
			URL     string `json:"url"`
			FileURI string `json:"file_uri"`
			FileUri string `json:"fileUri"`
		} `json:"data"`
	}
	if json.Unmarshal(result, &response) != nil || len(response.Data) == 0 {
		return ""
	}
	return firstNonEmptyString(response.Data[0].URL, response.Data[0].FileURI, response.Data[0].FileUri)
}

func imageTaskErrorJSON(errorType, message string) json.RawMessage {
	data, _ := json.Marshal(map[string]string{"type": errorType, "message": message})
	return data
}
