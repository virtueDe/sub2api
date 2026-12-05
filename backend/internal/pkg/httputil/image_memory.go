package httputil

import (
	"context"
	"fmt"
)

const (
	imageMemoryExpansion  = int64(16)
	imageMemoryFixed      = int64(2 << 20)
	imageMemoryMaxWaiting = 256
	// A 200-image submission can all be waiting before a slow upload frees
	// space. Keep a separate user ceiling and the existing round-robin order.
	imageMemoryMaxUserWaiting = 200
	// ImageMultipartUnknownLength marks a form upload whose decoded length
	// cannot be inferred from HTTP (chunked or compressed).
	ImageMultipartUnknownLength int64 = -2
)

type imageMemoryWaiter struct {
	user, bytes int64
	ready       chan struct{}
	granted     bool
}
type imageMemoryQueue struct {
	users   map[int64][]*imageMemoryWaiter
	order   []int64
	waiting int
	used    int64
}

func (b *BodyMemoryBudget) imageLimit() int64 {
	// Keep a share of the existing budget available to non-image requests.
	return b.limit - min(b.limit/8, 64<<20)
}

// AdmitImageRequestMemory waits before the first body read. The envelope covers
// ingress, retained parsed fields, audit JSON/data URLs and a conversion attempt.
// Unknown form uploads get a bounded working allowance. Other unknown sizes
// request the full budget. Actual reads always charge their allocations.
func AdmitImageRequestMemory(ctx context.Context, userID, sizeHint int64) (context.Context, func(), error) {
	parent, _ := ctx.Value(bodyMemoryReservationKey{}).(*bodyMemoryReservation)
	if parent == nil {
		return ctx, func() {}, nil
	}
	parent.mu.Lock()
	b, closed, alreadyRead := parent.budget, parent.closed, parent.bytes != 0
	parent.mu.Unlock()
	if b.parentImageBudget != nil {
		return ctx, func() {}, nil
	} // Detached execution owns its admission.
	if closed || alreadyRead {
		return ctx, nil, ErrRequestBodyMemoryBudget
	}
	amount := b.imageLimit()
	if sizeHint == ImageMultipartUnknownLength {
		// Start with room to prepare a multi-MiB image so simultaneous readers
		// do not all need to grow while holding their ingress buffers. Scale
		// down with the instance, leaving room for other in-flight uploads.
		amount = min(amount, max(imageMemoryFixed, min(amount/16, 128<<20)))
	} else if sizeHint >= 0 {
		if sizeHint > amount {
			return ctx, nil, ErrRequestBodyMemoryBudget
		}
		if amount >= imageMemoryFixed && sizeHint <= (amount-imageMemoryFixed)/imageMemoryExpansion {
			amount = sizeHint*imageMemoryExpansion + imageMemoryFixed
		}
	}
	if err := b.acquireImageMemory(ctx, userID, amount); err != nil {
		return ctx, nil, err
	}
	working := NewBodyMemoryBudget(amount)
	working.owners, working.parentImageBudget = 1, b
	r := &bodyMemoryReservation{budget: working}
	return context.WithValue(ctx, bodyMemoryReservationKey{}, r), r.release, nil
}

func (b *BodyMemoryBudget) acquireImageMemory(ctx context.Context, userID, amount int64) error {
	b.mu.Lock()
	if err := ctx.Err(); err != nil {
		b.mu.Unlock()
		return err
	}
	if amount <= 0 || amount > b.imageLimit() {
		b.mu.Unlock()
		return ErrRequestBodyMemoryBudget
	}
	if b.images == nil {
		b.images = &imageMemoryQueue{users: make(map[int64][]*imageMemoryWaiter)}
	}
	q := b.images
	if q.waiting >= imageMemoryMaxWaiting || len(q.users[userID]) >= imageMemoryMaxUserWaiting {
		b.mu.Unlock()
		return ErrRequestBodyMemoryBudget
	}
	w := &imageMemoryWaiter{user: userID, bytes: amount, ready: make(chan struct{})}
	if len(q.users[userID]) == 0 {
		q.order = append(q.order, userID)
	}
	q.users[userID] = append(q.users[userID], w)
	q.waiting++
	b.scheduleImagesLocked()
	b.mu.Unlock()
	select {
	case <-w.ready:
		if err := ctx.Err(); err != nil {
			b.releaseImageMemory(amount)
			return err
		}
		return nil
	case <-ctx.Done():
		b.mu.Lock()
		granted := w.granted
		if !granted {
			waiters := q.users[userID]
			for i, other := range waiters {
				if other == w {
					waiters = append(waiters[:i], waiters[i+1:]...)
					break
				}
			}
			q.waiting--
			if len(waiters) == 0 {
				delete(q.users, userID)
				for i, u := range q.order {
					if u == userID {
						q.order = append(q.order[:i], q.order[i+1:]...)
						break
					}
				}
			} else {
				q.users[userID] = waiters
			}
			b.scheduleImagesLocked()
		}
		b.mu.Unlock()
		if granted {
			b.releaseImageMemory(amount)
		}
		return ctx.Err()
	}
}

// Round robin between users, FIFO within one user. An older large request is
// allowed to accumulate capacity; later small requests cannot starve it forever.
func (b *BodyMemoryBudget) scheduleImagesLocked() {
	q := b.images
	if q == nil {
		return
	}
	for len(q.order) > 0 {
		user := q.order[0]
		w := q.users[user][0]
		if w.bytes > b.limit-b.used || w.bytes > b.imageLimit()-q.used {
			return
		}
		q.order = q.order[1:]
		waiters := q.users[user][1:]
		if len(waiters) > 0 {
			q.users[user] = waiters
			q.order = append(q.order, user)
		} else {
			delete(q.users, user)
		}
		q.waiting--
		q.used += w.bytes
		b.used += w.bytes
		w.granted = true
		close(w.ready)
	}
}

func (b *BodyMemoryBudget) releaseImageMemory(amount int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= amount
	b.images.used -= amount
	b.scheduleImagesLocked()
}

// FinishImagePreparation replaces this scope's peak estimate with the bytes it
// still needs while the upstream runs. Other owners (including detached work)
// keep their charges. A retry or response conversion can grow the budget again.
func FinishImagePreparation(ctx context.Context, retained int64) {
	r, _ := ctx.Value(bodyMemoryReservationKey{}).(*bodyMemoryReservation)
	if r == nil || r.budget.parentImageBudget == nil || retained < 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || retained > r.bytes {
		return
	}
	b := r.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= r.bytes - retained
	r.bytes = retained
	if unused := b.limit - b.used; unused > 0 {
		b.limit = b.used
		b.parentImageBudget.releaseImageMemory(unused)
	}
}

// The caller holds the private budget mutex. Never wait here: holding raw data
// while waiting for another conversion grant could deadlock all admitted work.
func (b *BodyMemoryBudget) growImageBudgetLocked(extra int64) bool {
	parent := b.parentImageBudget
	if parent == nil {
		return false
	}
	parent.mu.Lock()
	defer parent.mu.Unlock()
	if extra > parent.limit-parent.used || extra > parent.imageLimit()-parent.images.used {
		return false
	}
	parent.used += extra
	parent.images.used += extra
	b.limit += extra
	return true
}

// ReserveImageWorkingMemory accounts conservative peak byte representations
// before parsing/encoding. It never waits while holding a raw request. Separate
// attempt/audit scopes refund their bytes, so retries cannot accumulate charges.
func ReserveImageWorkingMemory(ctx context.Context, bodyBytes int, copies int64) error {
	if bodyBytes < 0 || copies < 0 || int64(bodyBytes) > (int64(^uint64(0)>>1)-(64<<10))/max(copies, 1) {
		return fmt.Errorf("image representation: %w", ErrRequestBodyMemoryBudget)
	}
	return ReserveRequestBodyMemory(ctx, int64(bodyBytes)*copies+(64<<10))
}
