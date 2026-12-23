package service

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

//go:embed dedicated_line_email.html
var lineAlertHTML string

var lineAlertTemplate = template.Must(template.New("dedicated-line").Parse(lineAlertHTML))

const lineAlertTimeFormat = "2006-01-02 15:04:05 UTC-07:00"

// Pass only the fields needed in the message, never the upstream credentials.
type lineAlertMail struct {
	Subject, SiteName, UsersURL                 string
	UserID, TransferID                          int64
	BillID                                      int64
	LineName, KeyTail, EventTime                string
	Email, Frozen, Credit, Units                string
	Customer                                    bool
	Billing, ReviewRequired                     bool
	Cycle, PeriodStart, PeriodEnd               string
	BillUnits, CostPrice, SalePrice, BillAmount string
	ModelItems                                  []LineModelItem
	Remaining, Threshold                        string
	DashboardURL, UnsubscribeURL                string
}

func lineMailAmount(amount decimal.Decimal) string {
	value := amount.String()
	if _, fraction, _ := strings.Cut(value, "."); len(fraction) < 2 {
		return amount.StringFixed(2)
	}
	return value
}

func transferAlertMail(t *LineTransfer) lineAlertMail {
	credit := decimal.NewFromInt(t.CostUnits).DivRound(decimal.NewFromInt(DedicatedLineUnitsPerDollar), 2)
	return lineAlertMail{
		Subject: fmt.Sprintf("专线余额转移申请 #%d 待处理", t.ID),
		UserID:  t.UserID, TransferID: t.ID, Email: t.Email, LineName: t.Name, KeyTail: t.KeyTail,
		EventTime: t.CreatedAt.Local().Format(lineAlertTimeFormat),
		Frozen:    lineMailAmount(t.Amount), Credit: credit.StringFixed(2), Units: formatOpsReportInteger(t.CostUnits),
	}
}

func exhaustionAlertMail(l *DedicatedLine) lineAlertMail {
	return lineAlertMail{
		Subject: fmt.Sprintf("专线额度已用尽 · 用户 ID %d", l.UserID),
		UserID:  l.UserID, LineName: l.Name, KeyTail: l.KeyTail,
		EventTime: l.ExhaustedAt.Local().Format(lineAlertTimeFormat),
	}
}

func runpayBillMail(bill *DedicatedLineBill, customer bool) lineAlertMail {
	if bill == nil {
		return lineAlertMail{}
	}
	cycle := "周结"
	if bill.Cycle == DedicatedLineSettlementDaily {
		cycle = "日结"
	}
	subject := fmt.Sprintf("跑付专线账单 #%d", bill.ID)
	if bill.ReviewRequired {
		subject += " 需要核对"
	}
	return lineAlertMail{
		Billing: true, Customer: customer, ReviewRequired: bill.ReviewRequired, BillID: bill.ID,
		Subject: subject, UserID: bill.UserID, LineName: bill.LineName, KeyTail: bill.KeyTail, Cycle: cycle,
		PeriodStart: bill.PeriodStart.In(dedicatedLineBillingLocation).Format("2006-01-02 15:04"),
		PeriodEnd:   bill.PeriodEnd.Add(-time.Minute).In(dedicatedLineBillingLocation).Format("2006-01-02 15:04"),
		EventTime:   bill.GeneratedAt.In(dedicatedLineBillingLocation).Format("2006-01-02 15:04"),
		BillUnits:   formatOpsReportInteger(bill.UsedUnits), CostPrice: lineMailAmount(bill.CostPrice),
		SalePrice: lineMailAmount(bill.SalePrice), BillAmount: lineMailAmount(bill.Amount), ModelItems: bill.ModelItems,
	}
}

func customerLineMail(l *DedicatedLine, remaining, threshold decimal.Decimal) lineAlertMail {
	m := lineAlertMail{
		Customer: true, Subject: "专线余额不足", LineName: l.Name, KeyTail: l.KeyTail,
		Remaining: "$" + lineMailAmount(remaining), Threshold: lineMailAmount(threshold),
		EventTime: l.CheckedAt.Local().Format(lineAlertTimeFormat),
	}
	if l.Quota.Available == 0 {
		m.Subject = "专线额度已用尽"
		m.Threshold = ""
	} else if remaining.IsZero() {
		// The smallest positive upstream amount can round to zero at 8 places.
		m.Remaining = "< $0.00000001"
	}
	return m
}

func (m lineAlertMail) render(settings map[string]string) (string, error) {
	m.SiteName = strings.TrimSpace(settings[SettingKeySiteName])
	if m.SiteName == "" {
		m.SiteName = defaultSiteName
	}
	// A missing or invalid frontend address must not prevent a notification.
	base, err := url.Parse(strings.TrimSpace(settings[SettingKeyFrontendURL]))
	if err == nil && base.Scheme == "https" && base.Hostname() != "" && base.User == nil && base.RawQuery == "" && base.Fragment == "" {
		if m.Customer {
			m.DashboardURL = base.JoinPath("dashboard").String()
		} else {
			m.UsersURL = base.JoinPath("admin", "users").String()
		}
	}
	var body strings.Builder
	if err := lineAlertTemplate.Execute(&body, m); err != nil {
		return "", fmt.Errorf("render dedicated line email: %w", err)
	}
	return body.String(), nil
}

func (s *DedicatedLineService) sendLineAlert(ctx context.Context, mail lineAlertMail) error {
	settings, err := s.settings.GetMultiple(ctx, []string{SettingKeyOpsEmailNotificationConfig, SettingKeySiteName, SettingKeyFrontendURL})
	if err != nil {
		return fmt.Errorf("read dedicated line alert settings: %w", err)
	}
	raw := settings[SettingKeyOpsEmailNotificationConfig]
	if strings.TrimSpace(raw) == "" {
		return errors.New("ops alert email is not configured")
	}
	var cfg OpsEmailNotificationConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return fmt.Errorf("read ops email notification config: %w", err)
	}
	if !cfg.Alert.Enabled {
		return errors.New("ops alert email is disabled")
	}
	recipients := normalizeEmails(cfg.Alert.Recipients)
	if len(recipients) == 0 {
		return errors.New("no ops alert email recipients configured")
	}
	body, err := mail.render(settings)
	if err != nil {
		return err
	}

	// Like ops alerts, send separately and retry the event only if nobody
	// accepted it. Retrying the whole list would repeat the same payment notice.
	var failures []error
	for i, to := range recipients {
		if err := s.sendEmail(ctx, to, mail.Subject, body); err != nil {
			failures = append(failures, fmt.Errorf("recipient %d: %w", i+1, err))
		}
	}
	if len(failures) == len(recipients) {
		return errors.Join(failures...)
	}
	if len(failures) > 0 {
		slog.Warn("dedicated line email partially sent", "user_id", mail.UserID, "transfer_id", mail.TransferID, "error", errors.Join(failures...))
	}
	return nil
}
