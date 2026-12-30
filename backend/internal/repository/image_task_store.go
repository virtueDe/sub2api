package repository

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/imagetiming"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

const imageTaskKeyPrefix = "image_task:"

type imageTaskStore struct {
	rdb             *redis.Client
	fallbackSlot    chan struct{}
	availableMemory func(context.Context) (uint64, error)
}

func NewImageTaskStore(rdb *redis.Client) service.ImageTaskStore {
	return &imageTaskStore{rdb: rdb, fallbackSlot: make(chan struct{}, 1), availableMemory: imageTaskAvailableMemory}
}

func (s *imageTaskStore) Save(ctx context.Context, task *service.ImageTaskRecord, ttl time.Duration) (timingErr error) {
	phase := imagetiming.Start(ctx, "task_state_save", zap.String("task_id", task.ID), zap.String("task_status", task.Status))
	defer func() { phase.End(timingErr) }()
	data, err := json.Marshal(task)
	if err != nil {
		return err
	}
	return s.rdb.Set(ctx, imageTaskKey(task.ID), data, ttl).Err()
}

// Compare the exact Go JSON bytes, not Lua numbers: user and key IDs are
// int64. Never let an expired key or a stale upload owner publish a result.
const imageTaskCASCheck = `
local current=redis.call('GET',KEYS[1])
if not current then return -1 end
if current~=ARGV[1] then return 0 end
`
const imageTaskCASSet = `
if ARGV[3]=='0' then
    redis.call('SET',KEYS[1],ARGV[2],'KEEPTTL')
else
    redis.call('SET',KEYS[1],ARGV[2],'PX',ARGV[3])
end
return 1`

var imageTaskCAS = redis.NewScript(imageTaskCASCheck + imageTaskCASSet)

func (s *imageTaskStore) CompareAndSwap(ctx context.Context, before, after *service.ImageTaskRecord, ttl time.Duration) (bool, error) {
	return s.compareAndSwap(ctx, before, after, ttl, false)
}

func (s *imageTaskStore) compareAndSwap(ctx context.Context, before, after *service.ImageTaskRecord, ttl time.Duration, fallback bool) (bool, error) {
	if before.ID != after.ID || before.UserID != after.UserID || before.APIKeyID != after.APIKeyID || before.Status != service.ImageTaskStatusProcessing {
		return false, service.ErrImageTaskUnavailable
	}
	old, err := json.Marshal(before)
	if err != nil {
		return false, err
	}
	next, err := json.Marshal(after)
	if err != nil {
		return false, err
	}
	ms := ttl.Milliseconds()
	if ttl > 0 && ms == 0 {
		ms = 1
	}
	script := imageTaskCAS
	args := []any{old, next, ms}
	if fallback {
		if err := s.checkFallbackCapacity(ctx, len(next)); err != nil {
			return false, err
		}
		deadline := before.ExecutionUntil
		if before.UploadClaim != "" {
			deadline = before.UploadUntil
		}
		args = append(args, deadline)
		script = imageTaskFallbackCAS
	}
	changed, err := script.Run(ctx, s.rdb, []string{imageTaskKey(before.ID)}, args...).Int()
	if err != nil {
		return false, err
	}
	if changed == -2 {
		return false, errImageTaskFallbackCapacity
	}
	if changed == -1 {
		return false, service.ErrImageTaskNotFound
	}
	return changed == 1, nil
}

func (s *imageTaskStore) Get(ctx context.Context, id string) (timingTask *service.ImageTaskRecord, timingErr error) {
	phase := imagetiming.Start(ctx, "task_state_read", zap.String("task_id", id))
	defer func() { phase.End(timingErr) }()
	data, err := s.rdb.Get(ctx, imageTaskKey(id)).Bytes()
	if err != nil {
		if err == redis.Nil {
			return nil, service.ErrImageTaskNotFound
		}
		return nil, err
	}
	var task service.ImageTaskRecord
	if err := json.Unmarshal(data, &task); err != nil {
		return nil, err
	}
	return &task, nil
}

func imageTaskKey(id string) string {
	return imageTaskKeyPrefix + strings.TrimSpace(id)
}
