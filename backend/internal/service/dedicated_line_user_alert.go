package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

func (s *DedicatedLineService) notifyLineUser(ctx context.Context, l *DedicatedLine) error {
	user, err := s.repo.LineNotifyUser(ctx, l.UserID)
	if err != nil || user == nil || !user.BalanceNotifyEnabled {
		return err
	}
	effective, _, ok := s.balanceNotify.resolveUserEffectiveThreshold(ctx, user)
	if !ok || math.IsNaN(effective) || math.IsInf(effective, 0) {
		return nil
	}
	threshold := decimal.NewFromFloat(effective)
	remaining := l.SaleAmount(l.Quota.Available)
	if remaining.GreaterThanOrEqual(threshold) {
		return nil
	}

	recipients := filterVerifiedEmails(user.BalanceNotifyExtraEmails)
	// Only an unconfigured list permits fallback. Disabled, unverified and
	// unsubscribed addresses must never redirect a message to another inbox.
	if len(user.BalanceNotifyExtraEmails) == 0 && user.Email != "" {
		recipients = []string{user.Email} // verified by LineNotifyUser
	}
	if len(recipients) == 0 {
		return nil
	}
	settings, err := s.settings.GetMultiple(ctx, []string{SettingKeySiteName, SettingKeyFrontendURL})
	if err != nil {
		return err
	}
	mail := customerLineMail(l, remaining, threshold)
	var failures []error
	for i, to := range recipients {
		if err := s.sendLineUserAlert(ctx, l, threshold, to, mail, settings); err != nil {
			failures = append(failures, fmt.Errorf("dedicated line user recipient %d: %w", i+1, err))
		}
	}
	return errors.Join(failures...)
}

func (s *DedicatedLineService) sendLineUserAlert(ctx context.Context, l *DedicatedLine, threshold decimal.Decimal, to string, mail lineAlertMail, settings map[string]string) error {
	address, err := parseSMTPAddress(to, "recipient")
	if err != nil || !strings.EqualFold(address.Address, strings.TrimSpace(to)) || isReservedEmail(address.Address) {
		return nil
	}
	to = address.Address
	notifications := s.balanceNotify.notificationEmailService
	unsubscribed, err := notifications.IsUnsubscribed(ctx, to, NotificationEmailEventBalanceLow)
	if err != nil || unsubscribed {
		return err
	}
	id, err := s.repo.ClaimUserAlert(ctx, l, notificationEmailHash(to), threshold)
	if err != nil || id == 0 {
		return err
	}
	link, err := notifications.buildUnsubscribeURL(ctx, to, NotificationEmailEventBalanceLow)
	if err != nil {
		return err
	}
	if u, err := url.Parse(link); err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == "" {
		mail.UnsubscribeURL = link
	}
	body, err := mail.render(settings)
	if err != nil {
		return err
	}
	if err = s.sendEmail(ctx, to, mail.Subject, body); err != nil {
		return err
	}
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.repo.MarkUserAlerted(markCtx, id)
}
