//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func newLineAlertTest(send func(context.Context, string, string, string) error) (*DedicatedLineService, *lineTestRepo, *runtimeSettingRepoStub) {
	now := time.Now()
	r := &lineTestRepo{
		line: &DedicatedLine{
			ID: 1, UserID: 9, Enabled: true, CheckedAt: &now, KeyTail: "A8F2",
			EncryptedKey: "encrypted-secret", KeyDigest: "private-digest",
			LineSettings: LineSettings{Name: "<企业专线>", Endpoint: "https://upstream.test", Cost: decimal.NewFromInt(1), Sale: decimal.NewFromInt(2)},
			Quota:        LineQuota{Granted: 5000000, Available: 1000000},
		},
		notifyUser: &User{ID: 9, Email: "primary@example.test", BalanceNotifyEnabled: true},
		userClaims: make(map[string]int64), userNotified: make(map[int64]bool),
	}
	settings := lineAlertSettings()
	settings.values[SettingKeyBalanceLowNotifyEnabled] = "true"
	settings.values[SettingKeyBalanceLowNotifyThreshold] = "5"
	notify := &BalanceNotifyService{settingRepo: settings, notificationEmailService: NewNotificationEmailService(settings, nil)}
	return &DedicatedLineService{repo: r, settings: settings, balanceNotify: notify, sendEmail: send}, r, settings
}

func TestDedicatedLineCustomerSaleBalanceAndExhaustion(t *testing.T) {
	ctx := context.Background()
	var subjects []string
	var token string
	s, r, _ := newLineAlertTest(func(_ context.Context, to, subject, body string) error {
		subjects = append(subjects, to+" "+subject)
		if to == "ops@example.test" {
			require.Contains(t, body, "/admin/users")
			return nil
		}
		require.Equal(t, "primary@example.test", to)
		require.Contains(t, body, "&lt;企业专线&gt;")
		require.Contains(t, body, "A8F2")
		require.Contains(t, body, "https://example.test/dashboard")
		require.Contains(t, body, "退订余额提醒")
		_, tail, ok := strings.Cut(body, "https://example.test/api/v1/settings/email-unsubscribe?token=")
		require.True(t, ok)
		token, _, _ = strings.Cut(tail, `"`)
		for _, private := range []string{"encrypted-secret", "private-digest", "upstream.test", "1000000", "5000000", "原始额度", "成本", "/admin", "用户 ID", "用户管理"} {
			require.NotContains(t, body, private)
		}
		if subject == "专线余额不足" {
			require.Contains(t, body, "$4.00")
			require.Contains(t, body, "$5.00 USD")
		} else {
			require.Contains(t, body, "$0.00")
			require.NotContains(t, body, "提醒阈值")
		}
		return nil
	})
	r.line.Quota.Available = 1250000 // $5.00 sale, $2.50 cost
	require.NoError(t, s.monitor(ctx, 1))
	require.Empty(t, subjects)
	r.line.Quota.Available = 1000000
	require.NoError(t, s.monitor(ctx, 1))
	require.NoError(t, s.monitor(ctx, 1))
	r.line.Quota.Available = 0
	r.line.ExhaustedAt = r.line.CheckedAt
	require.NoError(t, s.monitor(ctx, 1))
	require.NoError(t, s.monitor(ctx, 1))
	require.Equal(t, []string{"primary@example.test 专线余额不足", "ops@example.test 专线额度已用尽 · 用户 ID 9", "primary@example.test 专线额度已用尽"}, subjects)
	require.Len(t, r.userNotified, 2)
	result, err := s.balanceNotify.notificationEmailService.Unsubscribe(ctx, token)
	require.NoError(t, err)
	require.Equal(t, NotificationEmailEventBalanceLow, result.Event)
	require.Equal(t, "primary@example.test", result.Email)
}

func TestDedicatedLineCustomerPreferences(t *testing.T) {
	for _, name := range []string{"global off", "user off", "threshold zero", "failed", "not checked", "unlimited", "disabled line", "no verified login", "reserved", "invalid", "disabled inbox", "unverified inbox", "unsubscribe primary", "unsubscribe extra", "legacy unsubscribe", "preference error"} {
		t.Run(name, func(t *testing.T) {
			s, r, settings := newLineAlertTest(func(context.Context, string, string, string) error {
				t.Fatal("unwanted email")
				return nil
			})
			user := r.notifyUser
			extra := NotifyEmailEntry{Email: "extra@example.test", Verified: true}
			switch name {
			case "global off":
				settings.values[SettingKeyBalanceLowNotifyEnabled] = "false"
			case "user off":
				user.BalanceNotifyEnabled = false
			case "threshold zero":
				settings.values[SettingKeyBalanceLowNotifyThreshold] = "0"
			case "failed":
				r.line.Failed = true
			case "not checked":
				r.line.CheckedAt = nil
			case "unlimited":
				r.line.Quota = LineQuota{Unlimited: true}
			case "disabled line":
				r.line.Enabled = false
			case "no verified login":
				user.Email = ""
			case "reserved":
				user.Email = "test" + LinuxDoConnectSyntheticEmailDomain
			case "invalid":
				user.Email = "missing-domain"
			case "disabled inbox":
				extra.Disabled = true
				user.BalanceNotifyExtraEmails = []NotifyEmailEntry{extra}
			case "unverified inbox":
				extra.Verified = false
				user.BalanceNotifyExtraEmails = []NotifyEmailEntry{extra}
			case "unsubscribe primary":
				settings.values[notificationEmailPreferenceKey(NotificationEmailEventBalanceLow, user.Email)] = "unsubscribed"
			case "unsubscribe extra":
				user.BalanceNotifyExtraEmails = []NotifyEmailEntry{extra}
				settings.values[notificationEmailPreferenceKey(NotificationEmailEventBalanceLow, extra.Email)] = "unsubscribed"
			case "legacy unsubscribe":
				settings.values[legacyNotificationEmailPreferenceKey(NotificationEmailEventBalanceLow, user.Email)] = "unsubscribed"
			case "preference error":
				settings.getValueFn = func(string) (string, error) { return "", errors.New("storage unavailable") }
			}
			err := s.monitor(context.Background(), 1)
			if name == "preference error" {
				require.ErrorContains(t, err, "storage unavailable")
			} else {
				require.NoError(t, err)
			}
			require.Empty(t, r.userClaims)
		})
	}
}

func TestDedicatedLineCustomerThresholdAndInboxRetries(t *testing.T) {
	ctx := context.Background()
	var sent []string
	s, r, _ := newLineAlertTest(func(_ context.Context, to, _, body string) error {
		sent = append(sent, to)
		require.Contains(t, body, "$10.00 USD")
		require.Contains(t, body, "$8.00")
		if len(sent) == 2 {
			return errors.New("SMTP unavailable")
		}
		return nil
	})
	r.line.Quota.Available = 2000000
	require.NoError(t, s.monitor(ctx, 1))
	require.Empty(t, sent)
	custom := 10.0
	r.notifyUser.BalanceNotifyThreshold = &custom
	r.notifyUser.BalanceNotifyExtraEmails = []NotifyEmailEntry{
		{Email: "first@example.test", Verified: true}, {Email: "FIRST@example.test", Verified: true},
		{Email: "off@example.test", Verified: true, Disabled: true}, {Email: "unverified@example.test"},
		{Email: "second@example.test", Verified: true},
	}
	require.ErrorContains(t, s.monitor(ctx, 1), "SMTP unavailable")
	require.Len(t, r.userNotified, 1)
	delete(r.userClaims, fmt.Sprintf("%d:%s", r.line.ID, notificationEmailHash("second@example.test"))) // lease expired
	custom = 20
	r.notifyUser.BalanceNotifyThresholdType = thresholdTypePercentage
	r.notifyUser.TotalRecharged = 50
	require.NoError(t, s.monitor(ctx, 1))
	require.Len(t, r.userNotified, 2)
	require.Equal(t, []string{"first@example.test", "second@example.test", "second@example.test"}, sent)
}

func TestDedicatedLineCustomerDirectExhaustionIndependentOfOps(t *testing.T) {
	for _, disabled := range []bool{true, false} {
		var sent []string
		s, r, settings := newLineAlertTest(func(_ context.Context, to, subject, _ string) error {
			require.Contains(t, subject, "已用尽")
			sent = append(sent, to)
			return nil
		})
		r.notifyUser.BalanceNotifyEnabled = !disabled
		r.line.Quota.Available = 0
		r.line.ExhaustedAt = r.line.CheckedAt
		if !disabled {
			settings.values[SettingKeyOpsEmailNotificationConfig] = ""
		}
		err := s.monitor(context.Background(), 1)
		if disabled {
			require.NoError(t, err)
			require.Equal(t, []string{"ops@example.test"}, sent)
		} else {
			require.Error(t, err)
			require.Equal(t, []string{"primary@example.test"}, sent)
		}
	}
}

func TestDedicatedLineMultipleLinesSendIndependentAlerts(t *testing.T) {
	var sent []string
	s, r, _ := newLineAlertTest(func(_ context.Context, to, subject, body string) error {
		line := "first"
		if strings.Contains(body, "Second line") {
			line = "second"
			require.Contains(t, body, "B123")
		} else {
			require.Contains(t, body, "A8F2")
		}
		sent = append(sent, line+" "+to+" "+subject)
		return nil
	})
	second := *r.line
	second.ID, second.Name, second.KeyTail, second.KeyDigest = 2, "Second line", "B123", "second-digest"
	r.extraLines = []*DedicatedLine{&second}
	ctx := context.Background()
	for range 2 {
		require.NoError(t, s.monitor(ctx, r.line.ID))
		require.NoError(t, s.monitor(ctx, second.ID))
	}
	require.Equal(t, []string{"first primary@example.test 专线余额不足", "second primary@example.test 专线余额不足"}, sent)
	for _, line := range []*DedicatedLine{r.line, &second} {
		line.Quota.Available = 0
		line.ExhaustedAt = line.CheckedAt
	}
	for range 2 {
		require.NoError(t, s.monitor(ctx, second.ID))
		require.NoError(t, s.monitor(ctx, r.line.ID))
	}
	require.Equal(t, []string{
		"first primary@example.test 专线余额不足", "second primary@example.test 专线余额不足",
		"second ops@example.test 专线额度已用尽 · 用户 ID 9", "second primary@example.test 专线额度已用尽",
		"first ops@example.test 专线额度已用尽 · 用户 ID 9", "first primary@example.test 专线额度已用尽",
	}, sent)
}
