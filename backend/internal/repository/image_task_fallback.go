package repository

import (
	"context"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/shirou/gopsutil/v4/mem"
)

const (
	maxFallbackRecordBytes = 16 << 20
	fallbackHostReserve    = 1 << 30
)

var errImageTaskFallbackCapacity = errors.New("insufficient or unknown memory for image task fallback")

func imageTaskAvailableMemory(ctx context.Context) (uint64, error) {
	vm, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return 0, err
	}
	return vm.Available, nil
}

// Only serialize fallback writes. Normal completions and polling never wait
// behind an R2 outage. Reserve room for JSON encoding and transport buffers.
func (s *imageTaskStore) CompareAndSwapFallback(ctx context.Context, before, after *service.ImageTaskRecord, ttl time.Duration) (bool, error) {
	if ttl <= 0 || after.Status != service.ImageTaskStatusCompleted || after.ResultRef != nil || len(after.Result) == 0 || len(after.Result) > maxFallbackRecordBytes {
		return false, errImageTaskFallbackCapacity
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	select {
	case s.fallbackSlot <- struct{}{}:
		defer func() { <-s.fallbackSlot }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	available, err := s.availableMemory(ctx)
	if err != nil {
		return false, err
	}
	if available < fallbackHostReserve+4*uint64(len(after.Result)) {
		return false, errImageTaskFallbackCapacity
	}
	return s.compareAndSwap(ctx, before, after, ttl, true)
}

// Preflight before sending a large payload. Repeat inside the actual CAS so
// competing workers cannot consume the same headroom. With maxmemory=0 the
// physical limit still applies. Allow for allocator overhead and AOF buffers.
const imageTaskMemoryGuard = `
local function fits(bytes)
    local info = redis.call('INFO', 'memory')
    local function field(name)
        return tonumber(string.match(info, '\n' .. name .. ':(%d+)\r\n') or '')
    end
    local used, total, limit = field('used_memory'), field('total_system_memory'), field('maxmemory')
    if not used or used <= 0 or not total or total <= 0 or not limit then return false end
    if limit > 0 then total = math.min(total, limit) end
    return used + 2 * bytes <= total * 0.85
end
`

var imageTaskFallbackCheck = redis.NewScript(imageTaskMemoryGuard + `
if fits(tonumber(ARGV[1])) then return 1 end
return 0`)

var imageTaskFallbackCAS = redis.NewScript(imageTaskCASCheck + imageTaskMemoryGuard + `
local deadline = tonumber(ARGV[4])
if deadline > 0 then
    local now = redis.call('TIME')
    if now[1] * 1000 + math.floor(now[2] / 1000) >= deadline then
        return redis.error_reply('image task claim expired')
    end
end
if not fits(#ARGV[2]) then return -2 end
` + imageTaskCASSet)

func (s *imageTaskStore) checkFallbackCapacity(ctx context.Context, size int) error {
	if size > maxFallbackRecordBytes {
		return errImageTaskFallbackCapacity
	}
	ok, err := imageTaskFallbackCheck.Run(ctx, s.rdb, nil, size).Int()
	if err != nil {
		return err
	}
	if ok != 1 {
		return errImageTaskFallbackCapacity
	}
	return nil
}
