package service

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"time"

	"golang.org/x/sync/errgroup"
)

// A claim is shared across processes and survives a restart. A positive
// observation starts a new episode, whereas a failed query never means zero.
func (s *DedicatedLineService) run(ctx context.Context) {
	defer close(s.done)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		ids, err := s.repo.Due(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("list dedicated lines", "error", err)
		}
		var batch errgroup.Group
		batch.SetLimit(4)
		for _, userID := range ids {
			if ctx.Err() != nil {
				break
			}
			batch.Go(func() error {
				if err := s.monitor(ctx, userID); err != nil && ctx.Err() == nil {
					slog.Warn("dedicated line check failed", "user_id", userID, "error", err)
				}
				return nil
			})
		}
		_ = batch.Wait()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *DedicatedLineService) runTransferNotifications(ctx context.Context) {
	defer close(s.transferNotifyDone)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		s.processTransferNotifications(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.transferNotifyWake:
		}
	}
}

func (s *DedicatedLineService) monitor(ctx context.Context, userID int64) error {
	l, err := s.repo.Get(ctx, userID)
	if err != nil || l == nil || !l.Enabled {
		return err
	}
	// A failed check cannot create a zero event or cancel an already observed
	// one. Keep delivery retries independent of subsequent query failures.
	checkErr := s.refresh(ctx, l)
	l, err = s.repo.Get(ctx, userID)
	if err != nil || l == nil || !l.Enabled || l.ExhaustedAt == nil || l.CheckedAt == nil {
		return errors.Join(checkErr, err)
	}
	return errors.Join(checkErr, s.alert(ctx, l))
}

func (s *DedicatedLineService) alert(ctx context.Context, l *DedicatedLine) error {
	claimed, err := s.repo.ClaimAlert(ctx, l)
	if err != nil || !claimed {
		return err
	}
	admin, err := s.users.GetFirstAdmin(ctx)
	if err != nil {
		return err
	}
	body := fmt.Sprintf("<p>用户 ID %d 的专线「%s」（Key 尾号 %s）于 %s 检测到额度已用尽。</p><p>请在用户管理中核对专线及待转移申请。</p>",
		l.UserID, html.EscapeString(l.Name), html.EscapeString(l.KeyTail), l.ExhaustedAt.Format(time.RFC3339))
	if err = s.sendEmail(ctx, admin.Email, "专线额度已用尽", body); err != nil {
		return err
	}
	// Finish recording successful delivery even if shutdown has started.
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.repo.MarkAlerted(markCtx, l)
}
