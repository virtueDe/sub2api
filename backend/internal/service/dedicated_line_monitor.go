package service

import (
	"context"
	"errors"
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
		s.usage.mu.Lock()
		s.usage.expireLocked(time.Now())
		s.usage.mu.Unlock()
		ids, err := s.repo.Due(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("list dedicated lines", "error", err)
		}
		var batch errgroup.Group
		batch.SetLimit(4)
		for _, lineID := range ids {
			if ctx.Err() != nil {
				break
			}
			batch.Go(func() error {
				if err := s.monitor(ctx, lineID); err != nil && ctx.Err() == nil {
					slog.Warn("dedicated line check failed", "line_id", lineID, "error", err)
				}
				return nil
			})
		}
		_ = batch.Wait()
		s.processRunpayBillNotifications(ctx)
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

func (s *DedicatedLineService) monitor(ctx context.Context, lineID int64) error {
	l, err := s.repo.Get(ctx, lineID)
	if err != nil || l == nil || !l.Enabled || l.BillsFromRecords() {
		return err
	}
	// A failed check cannot create a zero event or cancel an already observed
	// one. Keep delivery retries independent of subsequent query failures.
	checkErr := s.refresh(ctx, l)
	l, err = s.repo.Get(ctx, lineID)
	if err != nil || l == nil || !l.Enabled || l.CheckedAt == nil {
		return errors.Join(checkErr, err)
	}
	var adminErr, userErr error
	if l.ExhaustedAt != nil {
		adminErr = s.alert(ctx, l)
	}
	if checkErr == nil && !l.Failed && !l.Quota.Unlimited && l.BillingMode != DedicatedLineBillingRunpay {
		userErr = s.notifyLineUser(ctx, l)
	}
	return errors.Join(checkErr, adminErr, userErr)
}

func (s *DedicatedLineService) alert(ctx context.Context, l *DedicatedLine) error {
	claimed, err := s.repo.ClaimAlert(ctx, l)
	if err != nil || !claimed {
		return err
	}
	if err = s.sendLineAlert(ctx, exhaustionAlertMail(l)); err != nil {
		return err
	}
	// Finish recording successful delivery even if shutdown has started.
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.repo.MarkAlerted(markCtx, l)
}
