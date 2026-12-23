package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

func (s *DedicatedLineService) processRunpayBillNotifications(ctx context.Context) {
	bills, err := s.repo.DueRunpayBillNotifications(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("list runpay bill notifications", "error", err)
		}
		return
	}
	var batch errgroup.Group
	batch.SetLimit(4)
	for _, bill := range bills {
		if ctx.Err() != nil {
			break
		}
		bill := bill
		batch.Go(func() error {
			if err := s.notifyRunpayBill(ctx, bill); err != nil && ctx.Err() == nil {
				slog.Warn("runpay bill notification failed", "bill_id", bill.ID, "user_id", bill.UserID, "error", err)
			}
			return nil
		})
	}
	_ = batch.Wait()
}

func (s *DedicatedLineService) notifyRunpayBill(ctx context.Context, bill DedicatedLineBill) error {
	var failures []error
	if err := s.notifyRunpayBillUser(ctx, bill); err != nil {
		failures = append(failures, fmt.Errorf("user notification: %w", err))
	}
	if err := s.notifyRunpayBillAdmin(ctx, bill); err != nil {
		failures = append(failures, fmt.Errorf("admin notification: %w", err))
	}
	return errors.Join(failures...)
}

func (s *DedicatedLineService) notifyRunpayBillUser(ctx context.Context, bill DedicatedLineBill) error {
	claimed, err := s.repo.ClaimRunpayBillNotification(ctx, bill.ID, "user")
	if err != nil || !claimed {
		return err
	}
	user, err := s.repo.LineNotifyUser(ctx, bill.UserID)
	if err != nil {
		return err
	}
	if user == nil || strings.TrimSpace(user.Email) == "" {
		return errors.New("no verified user email is available")
	}
	settings, err := s.settings.GetMultiple(ctx, []string{SettingKeySiteName, SettingKeyFrontendURL})
	if err != nil {
		return err
	}
	mail := runpayBillMail(&bill, true)
	body, err := mail.render(settings)
	if err != nil {
		return err
	}
	if err := s.sendEmail(ctx, user.Email, mail.Subject, body); err != nil {
		return err
	}
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.repo.MarkRunpayBillNotified(markCtx, bill.ID, "user")
}

func (s *DedicatedLineService) notifyRunpayBillAdmin(ctx context.Context, bill DedicatedLineBill) error {
	claimed, err := s.repo.ClaimRunpayBillNotification(ctx, bill.ID, "admin")
	if err != nil || !claimed {
		return err
	}
	if err := s.sendLineAlert(ctx, runpayBillMail(&bill, false)); err != nil {
		return err
	}
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.repo.MarkRunpayBillNotified(markCtx, bill.ID, "admin")
}
