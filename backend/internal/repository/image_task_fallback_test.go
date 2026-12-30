package repository

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type unavailableTaskObjects struct {
	writes atomic.Int32
}

func (o *unavailableTaskObjects) Put(context.Context, string, []byte) error {
	o.writes.Add(1)
	return context.DeadlineExceeded
}

func (*unavailableTaskObjects) Open(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("no readable object")
}

func fallbackTestStore(t *testing.T, rdb *redis.Client) *imageTaskStore {
	t.Helper()
	store, ok := NewImageTaskStore(rdb).(*imageTaskStore)
	require.True(t, ok)
	store.availableMemory = func(context.Context) (uint64, error) { return 2 << 30, nil }
	return store
}

func exerciseImageTaskFallback(t *testing.T, store *imageTaskStore, success bool) {
	t.Helper()
	ctx := service.WithImageUpstreamResponsePassthrough(t.Context(), true)
	objects := &unavailableTaskObjects{}
	cfg := &config.Config{ImageTaskResultTTLSeconds: 600}
	cfg.ImageTaskResults.WritePercent = 100
	svc := service.ProvideImageTaskService(store, nil, cfg, objects)
	owner := service.ImageTaskOwner{UserID: 7, APIKeyID: 9}
	task, err := svc.Create(ctx, owner)
	require.NoError(t, err)
	result := []byte(`{"data":[{"url":"https://images.test/1.png"}],"gemini":[{"thoughtSignature":"` + strings.Repeat("x", 1<<20) + `"}]}`)
	failure, err := svc.CompleteWithOutcome(ctx, task.ID, http.StatusOK, result)
	require.NoError(t, err)
	require.EqualValues(t, 1, objects.writes.Load())
	// Poll from a fresh process with no object client. No retry or new model call.
	reader := service.NewImageTaskService(store)
	got, err := reader.Get(ctx, owner, task.ID)
	require.NoError(t, err)
	ttl, err := store.rdb.PTTL(ctx, imageTaskKey(task.ID)).Result()
	require.NoError(t, err)
	require.InDelta(t, 600, ttl.Seconds(), 5)
	if !success {
		require.NotNil(t, failure)
		require.Equal(t, http.StatusServiceUnavailable, failure.StatusCode)
		require.Equal(t, service.ImageTaskStatusFailed, got.Status)
		require.Empty(t, got.Result)
		require.NotContains(t, string(got.Error), "deadline")
		return
	}
	require.Nil(t, failure)
	require.Equal(t, service.ImageTaskStatusCompleted, got.Status)
	require.Equal(t, http.StatusOK, got.HTTPStatus)
	require.True(t, bytes.Equal(result, got.Result))
	require.Equal(t, "https://images.test/1.png", got.ImageURL)
	owner.APIKeyID++
	_, err = reader.Get(ctx, owner, task.ID)
	require.ErrorIs(t, err, service.ErrImageTaskNotFound)
}

func TestImageTaskFallbackCapacity(t *testing.T) {
	const healthy = "# Memory\r\nused_memory:33554432\r\ntotal_system_memory:1073741824\r\nmaxmemory:0\r\n"
	const full = "# Memory\r\nused_memory:912000000\r\ntotal_system_memory:1073741824\r\nmaxmemory:0\r\n"
	const limited = "# Memory\r\nused_memory:33554432\r\ntotal_system_memory:1073741824\r\nmaxmemory:40000000\r\n"
	for _, tc := range []struct {
		name, initial, final string
		checks               int32
		success              bool
	}{
		{"unlimited Redis still checks physical RAM", healthy, healthy, 2, true},
		{"low host memory", healthy, healthy, 0, false},
		{"maxmemory would be exceeded", limited, healthy, 1, false},
		{"no maxmemory but host limit reached", full, healthy, 1, false},
		{"missing maxmemory", strings.TrimSuffix(healthy, "maxmemory:0\r\n"), healthy, 1, false},
		{"INFO denied", "", healthy, 1, false},
		{"another writer consumed headroom", healthy, full, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mr := miniredis.RunT(t)
			rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			t.Cleanup(func() { _ = rdb.Close() })
			store := fallbackTestStore(t, rdb)
			if tc.checks == 0 {
				store.availableMemory = func(context.Context) (uint64, error) { return fallbackHostReserve, nil }
			}
			// Miniredis does not implement INFO memory. Stub this command only,
			// including the second read inside the compare-and-swap script.
			var checks atomic.Int32
			mr.Server().SetPreHook(func(c *server.Peer, cmd string, args ...string) bool {
				if cmd != "INFO" || len(args) != 1 || args[0] != "memory" {
					return false
				}
				info := tc.initial
				if checks.Add(1) > 1 {
					info = tc.final
				}
				if info == "" {
					c.WriteError("NOPERM memory unavailable")
				} else {
					c.WriteBulk(info)
				}
				return true
			})
			exerciseImageTaskFallback(t, store, tc.success)
			require.Equal(t, tc.checks, checks.Load())
		})
	}
}

func TestImageTaskFallbackPreservesWinnerAndExpiry(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	store := fallbackTestStore(t, rdb)
	ctx := t.Context()
	mr.Server().SetPreHook(func(c *server.Peer, cmd string, _ ...string) bool {
		if cmd != "INFO" {
			return false
		}
		c.WriteBulk("# Memory\r\nused_memory:1024\r\ntotal_system_memory:1073741824\r\nmaxmemory:0\r\n")
		return true
	})
	task := &service.ImageTaskRecord{
		ID: "imgtask_claim", UserID: 7, APIKeyID: 9, Status: service.ImageTaskStatusProcessing,
		UploadClaim: "owner", UploadUntil: time.Now().Add(time.Minute).UnixMilli(),
	}
	require.NoError(t, store.Save(ctx, task, time.Minute))
	next := *task
	next.Status, next.Result = service.ImageTaskStatusCompleted, []byte(`{"gemini":[{}]}`)
	next.UploadClaim, next.UploadUntil = "", 0
	// Even when the raw result fits, the whole encoded Redis record must fit.
	oversized := next
	oversized.Result = []byte(`"` + strings.Repeat("x", maxFallbackRecordBytes-2) + `"`)
	changed, err := store.CompareAndSwapFallback(ctx, task, &oversized, time.Hour)
	require.ErrorIs(t, err, errImageTaskFallbackCapacity)
	require.False(t, changed)
	// A worker receiving a late storage failure must not extend a winner's TTL.
	winner := next
	winner.Result = []byte(`{"gemini":[{"text":"winner"}]}`)
	changed, err = store.CompareAndSwap(ctx, task, &winner, time.Minute)
	require.NoError(t, err)
	require.True(t, changed)
	changed, err = store.CompareAndSwapFallback(ctx, task, &next, time.Hour)
	require.NoError(t, err)
	require.False(t, changed)
	got, err := store.Get(ctx, task.ID)
	require.NoError(t, err)
	require.Equal(t, &winner, got)
	require.Equal(t, time.Minute, mr.TTL(imageTaskKey(task.ID)))
	mr.FastForward(2 * time.Minute)
	changed, err = store.CompareAndSwapFallback(ctx, task, &next, time.Hour)
	require.ErrorIs(t, err, service.ErrImageTaskNotFound)
	require.False(t, changed)
	require.False(t, mr.Exists(imageTaskKey(task.ID)))

	task.UploadUntil = time.Now().Add(-time.Minute).UnixMilli()
	require.NoError(t, store.Save(ctx, task, time.Minute))
	changed, err = store.CompareAndSwapFallback(ctx, task, &next, time.Hour)
	require.ErrorContains(t, err, "claim expired")
	require.False(t, changed)
}
