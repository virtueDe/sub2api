package httputil

import (
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func waitImageQueue(t *testing.T, budget *BodyMemoryBudget, n int) {
	t.Helper()
	require.Eventually(t, func() bool {
		budget.mu.Lock()
		defer budget.mu.Unlock()
		return budget.images != nil && budget.images.waiting == n
	}, time.Second, time.Millisecond)
}

func TestImageMemoryFairQueueAndCancel(t *testing.T) {
	b := NewBodyMemoryBudget(1024)
	require.NoError(t, b.acquireImageMemory(context.Background(), 1, b.imageLimit()))
	ready := make(chan func(), 3)
	start := func(user int64, ctx context.Context, result chan<- func()) {
		go func() {
			if b.acquireImageMemory(ctx, user, b.imageLimit()) == nil {
				result <- func() { b.releaseImageMemory(b.imageLimit()) }
			}
		}()
	}
	start(1, context.Background(), ready)
	waitImageQueue(t, b, 1)
	start(1, context.Background(), ready)
	waitImageQueue(t, b, 2)
	cold := make(chan func(), 1)
	start(2, context.Background(), cold)
	waitImageQueue(t, b, 3)
	ctx, cancel := context.WithCancel(context.Background())
	start(3, ctx, ready)
	waitImageQueue(t, b, 4)
	cancel()
	waitImageQueue(t, b, 3)
	b.releaseImageMemory(b.imageLimit())
	select {
	case leave := <-ready:
		leave()
	case <-time.After(time.Second):
		t.Fatal("first user stalled")
	}
	select {
	case leave := <-cold:
		leave()
	case <-time.After(time.Second):
		t.Fatal("other user starved by first user's backlog")
	}
	select {
	case leave := <-ready:
		leave()
	case <-time.After(time.Second):
		t.Fatal("remaining request stalled")
	}
	require.Zero(t, requestBodyBudgetUsed(b))
	b.mu.Lock()
	defer b.mu.Unlock()
	require.Empty(t, b.images.users)
	require.Empty(t, b.images.order)
}

func TestImageMemoryDetachedAndNestedOwners(t *testing.T) {
	b := NewBodyMemoryBudget(32 << 20)
	base, releaseBase := WithRequestBodyMemoryBudget(context.Background(), b)
	defer releaseBase()
	ctx, release, err := AdmitImageRequestMemory(base, 1, -1)
	require.NoError(t, err)
	req := httptest.NewRequest("POST", "/", bytes.NewReader([]byte("short"))).WithContext(ctx)
	req.ContentLength = -1
	body, err := ReadRequestBodyWithPrealloc(req)
	require.NoError(t, err)
	require.Greater(t, cap(body), len(body))
	detached, done, err := DetachRequestBodyMemory(ctx, int64(cap(body)))
	require.NoError(t, err)
	scope, closeScope := WithRequestBodyMemoryScope(detached)
	require.NoError(t, ReserveImageWorkingMemory(scope, len(body), 8))
	release()
	releaseBase()
	require.Positive(t, requestBodyBudgetUsed(b))
	done()
	require.Positive(t, requestBodyBudgetUsed(b), "nested async work still owns the envelope")
	closeScope()
	closeScope()
	done()
	require.Zero(t, requestBodyBudgetUsed(b))
}

func TestImageMemoryQueuesEntireSingleUserBatchBeforeRead(t *testing.T) {
	b := NewBodyMemoryBudget(32 << 20)
	base, closeBase := WithRequestBodyMemoryBudget(t.Context(), b)
	defer closeBase()
	ctx, cancel := context.WithTimeout(base, 5*time.Second)
	defer cancel()
	_, release, err := AdmitImageRequestMemory(ctx, 1, -1)
	require.NoError(t, err)
	defer release()
	const edits = 200
	results := make(chan error, edits)
	for range edits {
		go func() {
			_, done, err := AdmitImageRequestMemory(ctx, 1, ImageMultipartUnknownLength)
			if err == nil {
				done()
			}
			results <- err
		}()
	}
	waitImageQueue(t, b, edits)
	release()
	for range edits {
		require.NoError(t, <-results)
	}
	require.Zero(t, requestBodyBudgetUsed(b))
}

func TestImageMemoryGrowthAndFailedConversionNeverWait(t *testing.T) {
	b := NewBodyMemoryBudget(8 << 20)
	base, done := WithRequestBodyMemoryBudget(context.Background(), b)
	defer done()
	ctx, release, err := AdmitImageRequestMemory(base, 1, 16)
	require.NoError(t, err)
	require.NoError(t, ReserveRequestBodyMemory(ctx, 3<<20), "URL conversion may grow a small ingress envelope")
	require.ErrorIs(t, ReserveRequestBodyMemory(ctx, 8<<20), ErrRequestBodyMemoryBudget)
	require.LessOrEqual(t, requestBodyBudgetUsed(b), b.imageLimit())
	release()
	require.Zero(t, requestBodyBudgetUsed(b))
}

func TestFinishImagePreparationPreservesOtherOwnersAndAllowsRegrowth(t *testing.T) {
	b := NewBodyMemoryBudget(32 << 20)
	base, closeBase := WithRequestBodyMemoryBudget(context.Background(), b)
	defer closeBase()
	request, closeRequest, err := AdmitImageRequestMemory(base, 1, -1)
	require.NoError(t, err)
	require.NoError(t, ReserveRequestBodyMemory(request, 2<<20))
	task, closeTask, err := DetachRequestBodyMemory(request, 2<<20)
	require.NoError(t, err)
	attempt, closeAttempt := WithRequestBodyMemoryScope(task)
	require.NoError(t, ReserveRequestBodyMemory(attempt, 8<<20))
	FinishImagePreparation(attempt, 1<<20)
	FinishImagePreparation(attempt, 1<<20)
	require.EqualValues(t, 3<<20, requestBodyBudgetUsed(b))
	closeRequest()
	closeTask()
	FinishImagePreparation(task, 0) // A closed owner cannot return a live attempt's charge.
	require.NoError(t, ReserveRequestBodyMemory(attempt, 4<<20))
	require.ErrorIs(t, ReserveRequestBodyMemory(attempt, b.imageLimit()), ErrRequestBodyMemoryBudget)
	closeAttempt()
	closeAttempt()
	require.Zero(t, requestBodyBudgetUsed(b))
	require.Zero(t, b.images.used)
}

func TestPreparedImageEditsShareBudgetWhileAwaitingUpstream(t *testing.T) {
	// Model only the byte reservations so production-sized concurrency does
	// not require gigabytes of test data. Keep all requests alive together.
	const edits = 95
	const size = 3426 << 10
	const retained = 3*size + (64 << 10)
	b := NewBodyMemoryBudget(3997 << 20)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.Greater(t, edits*(imageMemoryExpansion*size+imageMemoryFixed), b.imageLimit())
	t.Cleanup(func() {
		require.Zero(t, requestBodyBudgetUsed(b))
		require.Zero(t, b.images.used)
	})
	for range edits {
		base, closeBase := WithRequestBodyMemoryBudget(ctx, b)
		t.Cleanup(closeBase)
		req, closeRequest, err := AdmitImageRequestMemory(base, 1, size)
		require.NoError(t, err)
		t.Cleanup(closeRequest)
		require.NoError(t, ReserveRequestBodyMemory(req, size))
		attempt, closeAttempt := WithRequestBodyMemoryScope(req)
		t.Cleanup(closeAttempt)
		require.NoError(t, ReserveImageWorkingMemory(attempt, size, 8))
		FinishImagePreparation(attempt, retained)
	}
	require.EqualValues(t, edits*(size+retained), requestBodyBudgetUsed(b))
	t.Logf("%d edits awaiting upstream, %.2f GiB reserved", edits, float64(requestBodyBudgetUsed(b))/(1<<30))
}

func TestImageMemoryMixedBurst88(t *testing.T) {
	b := NewBodyMemoryBudget(128 << 20)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := make(chan struct{})
	results := make(chan error, 88)
	var active, peak atomic.Int64
	var wg sync.WaitGroup
	for i := range 88 {
		wg.Go(func() {
			<-start
			user := int64(467)
			if i >= 73 {
				user = int64(1000 + i)
			}
			size := 1 << 20
			if i%3 == 0 {
				size = 5 << 20
			}
			base, closeBase := WithRequestBodyMemoryBudget(ctx, b)
			defer closeBase()
			requestCtx, release, err := AdmitImageRequestMemory(base, user, int64(size))
			if err != nil {
				results <- err
				return
			}
			defer release()
			n := active.Add(1)
			defer active.Add(-1)
			for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
			}
			input := bytes.Repeat([]byte{'x'}, size)
			req := httptest.NewRequest("POST", "/images/edits", bytes.NewReader(input)).WithContext(requestCtx)
			body, err := ReadRequestBodyWithPrealloc(req)
			if err != nil || !bytes.Equal(body, input) {
				results <- fmt.Errorf("body changed: %w", err)
				return
			}
			for attempt := 0; attempt < 3; attempt++ {
				work, closeWork := WithRequestBodyMemoryScope(requestCtx)
				err = ReserveImageWorkingMemory(work, len(body), 8)
				closeWork()
				if err != nil {
					results <- err
					return
				}
			}
			if requestBodyBudgetUsed(b) > b.imageLimit() {
				results <- fmt.Errorf("budget exceeded")
				return
			}
			results <- nil
		})
	}
	close(start)
	wg.Wait()
	close(results)
	for err := range results {
		require.NoError(t, err)
	}
	require.Zero(t, requestBodyBudgetUsed(b))
	t.Logf("88 admitted, 73 from one user, max simultaneous=%d, final reserved bytes=0", peak.Load())
}
