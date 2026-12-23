//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

const sampleTokenQuota = `{"success":true,"data":{"total_granted":5000000,"total_used":1200000,"total_available":3800000,"unlimited_quota":false,"user_quota":{"total_available":999000000,"total_used":888000000}}}`

func TestDedicatedLineKeyOnly(t *testing.T) {
	q, err := decodeLineQuota(strings.NewReader(sampleTokenQuota))
	require.NoError(t, err)
	now := time.Now()
	line := DedicatedLine{LineSettings: LineSettings{Name: "Test", Endpoint: "https://line.example", Cost: decimal.NewFromInt(2), Sale: decimal.NewFromInt(3)}, Quota: *q,
		CheckedAt: &now, EncryptedKey: "encrypted", KeyDigest: "digest", Latest: &LineTransfer{ID: 1, CostUnits: 3000, Email: "hidden", Status: "pending"}}
	require.Nil(t, line.userView())
	line.Enabled = true
	view := line.userView()
	require.Equal(t, "15", view.Quota.Total.String())
	require.Equal(t, "3.6", view.Quota.Used.String())
	require.Equal(t, "11.4", view.Quota.Remaining.String())
	encoded, err := json.Marshal(view)
	require.NoError(t, err)
	for _, s := range []string{"user_quota", "999000000", "888000000", "endpoint", "encrypted", "hidden", "cost_price", "digest", "3800000"} {
		require.NotContains(t, string(encoded), s)
	}
	require.Contains(t, string(encoded), `"sale_price":"3"`)
}

func TestDedicatedLineQuotaRejectsMissingOrInvalid(t *testing.T) {
	for _, input := range []string{`{}`, `{"success":false,"data":{}}`, `{"success":true,"data":{"user_quota":{"total_available":0}}}`,
		`{"success":true,"data":{"total_granted":10,"total_used":10,"unlimited_quota":false}}`,
		`{"success":true,"data":{"total_granted":10,"total_used":0,"total_available":0}}`,
		`{"code":true,"data":{"total_granted":10,"total_used":0,"total_available":10,"unlimited_quota":false}}`,
		sampleTokenQuota + strings.Repeat(" ", 65536)} {
		q, err := decodeLineQuota(strings.NewReader(input))
		require.ErrorIs(t, err, errLineQuery)
		require.Nil(t, q)
	}
	q, err := decodeLineQuota(strings.NewReader(`{"code":true,"message":"ok","data":{"object":"token_usage","total_granted":5000000,"total_used":1200000,"total_available":3800000,"unlimited_quota":false,"user_quota":{"total_available":25000000,"total_used":8000000}}}`))
	require.NoError(t, err)
	require.EqualValues(t, 5000000, q.Granted)
	require.EqualValues(t, 1200000, q.Used)
	require.EqualValues(t, 3800000, q.Available)
	require.False(t, q.Unlimited)
	q, err = decodeLineQuota(strings.NewReader(`{"success":true,"data":{"total_used":40,"unlimited_quota":true,"user_quota":{"total_available":4745}}}`))
	require.NoError(t, err)
	require.True(t, q.Unlimited)
	require.Zero(t, q.Available)
}

type lineTestRepo struct {
	DedicatedLineRepository
	line              *DedicatedLine
	unpaidBills       []RunpayKeyBills
	extraLines        []*DedicatedLine
	notifyUser        *User
	userClaims        map[string]int64
	userNotified      map[int64]bool
	claimed           map[int64]bool
	notified          map[int64]bool
	transferClaimed   bool
	transferNotified  bool
	notificationStart chan struct{}
	notificationBlock <-chan struct{}
	monitorDue        chan struct{}
	lineNotifyCalls   int
}

func (r *lineTestRepo) Get(_ context.Context, id int64) (*DedicatedLine, error) {
	if r.line != nil && r.line.ID == id {
		return r.line, nil
	}
	for _, line := range r.extraLines {
		if line.ID == id {
			return line, nil
		}
	}
	return nil, nil
}
func (r *lineTestRepo) Save(_ context.Context, l *DedicatedLine) error {
	if l.ID == 0 {
		l.ID = 1
		l.Revision = 1
	}
	r.line = l
	return nil
}
func (r *lineTestRepo) List(_ context.Context, userID int64) ([]*DedicatedLine, error) {
	lines := make([]*DedicatedLine, 0, 1+len(r.extraLines))
	if r.line != nil && r.line.UserID == userID {
		lines = append(lines, r.line)
	}
	for _, line := range r.extraLines {
		if line.UserID == userID {
			lines = append(lines, line)
		}
	}
	return lines, nil
}
func (r *lineTestRepo) UnpaidRunpayBillsByKey(context.Context, int64) ([]RunpayKeyBills, error) {
	return r.unpaidBills, nil
}
func (r *lineTestRepo) RecordRunpayBilling(context.Context, int64, int64, time.Time) (*DedicatedLineBill, error) {
	return nil, nil
}
func (r *lineTestRepo) ListRunpayBills(_ context.Context, _ int64, page, pageSize int) (DedicatedLineBillPage, error) {
	return DedicatedLineBillPage{Items: []DedicatedLineBill{}, Page: page, PageSize: pageSize}, nil
}
func (r *lineTestRepo) SettleRunpayBill(context.Context, int64, int64, int64, int64) error {
	return nil
}
func (r *lineTestRepo) DueRunpayBillNotifications(context.Context) ([]DedicatedLineBill, error) {
	return nil, nil
}
func (r *lineTestRepo) ClaimRunpayBillNotification(context.Context, int64, string) (bool, error) {
	return false, nil
}
func (r *lineTestRepo) MarkRunpayBillNotified(context.Context, int64, string) error { return nil }
func (r *lineTestRepo) ClaimCheck(context.Context, *DedicatedLine) (bool, error)    { return false, nil }
func (r *lineTestRepo) ClaimAlert(_ context.Context, l *DedicatedLine) (bool, error) {
	if r.claimed[l.ID] {
		return false, nil
	}
	if r.claimed == nil {
		r.claimed = make(map[int64]bool)
	}
	r.claimed[l.ID] = true
	return true, nil
}
func (r *lineTestRepo) MarkAlerted(_ context.Context, l *DedicatedLine) error {
	if r.notified == nil {
		r.notified = make(map[int64]bool)
	}
	r.notified[l.ID] = true
	return nil
}
func (r *lineTestRepo) LineNotifyUser(context.Context, int64) (*User, error) {
	r.lineNotifyCalls++
	return r.notifyUser, nil
}
func (r *lineTestRepo) ClaimUserAlert(_ context.Context, l *DedicatedLine, hash string, _ decimal.Decimal) (int64, error) {
	hash = fmt.Sprintf("%d:%s", l.ID, hash)
	if l.Quota.Available == 0 {
		hash += ":empty"
	}
	if r.userClaims[hash] != 0 {
		return 0, nil
	}
	id := int64(len(r.userClaims) + 1)
	r.userClaims[hash] = id
	return id, nil
}
func (r *lineTestRepo) MarkUserAlerted(_ context.Context, id int64) error {
	r.userNotified[id] = true
	return nil
}
func (r *lineTestRepo) DueTransferNotifications(ctx context.Context) ([]LineTransfer, error) {
	if r.notificationStart != nil {
		select {
		case r.notificationStart <- struct{}{}:
		default:
		}
		select {
		case <-r.notificationBlock:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if r.transferNotified || r.line == nil || r.line.Latest == nil {
		return nil, nil
	}
	return []LineTransfer{*r.line.Latest}, nil
}
func (r *lineTestRepo) ClaimTransferNotification(context.Context, int64) (bool, error) {
	if r.transferClaimed || r.transferNotified {
		return false, nil
	}
	r.transferClaimed = true
	return true, nil
}
func (r *lineTestRepo) MarkTransferNotified(context.Context, int64) error {
	r.transferNotified = true
	return nil
}
func (r *lineTestRepo) Due(context.Context) ([]int64, error) {
	if r.monitorDue != nil {
		select {
		case r.monitorDue <- struct{}{}:
		default:
		}
	}
	return nil, nil
}
func (r *lineTestRepo) Freeze(context.Context, int64, int64, int64, decimal.Decimal) error {
	return nil
}

func lineAlertSettings() *runtimeSettingRepoStub {
	settings := newRuntimeSettingRepoStub()
	settings.values[SettingKeyOpsEmailNotificationConfig] = `{"alert":{"enabled":true,"recipients":[" ops@example.test ","OPS@example.test",""]},"report":{"enabled":true,"recipients":["report@example.test"]}}`
	settings.values[SettingKeySiteName] = "Example Site"
	settings.values[SettingKeyFrontendURL] = "https://example.test/"
	return settings
}

type lineTestCrypt struct{}

func (lineTestCrypt) Encrypt(key string) (string, error) { return "encrypted:" + key, nil }
func (lineTestCrypt) Decrypt(key string) (string, error) {
	return strings.TrimPrefix(key, "encrypted:"), nil
}

type lineTestTransport func(*http.Request) (*http.Response, error)

func (f lineTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestDedicatedLineConfigurationAndIsolation(t *testing.T) {
	ctx := context.Background()
	r := &lineTestRepo{}
	calls := 0
	s := DedicatedLineService{repo: r, crypt: lineTestCrypt{}, client: &http.Client{Transport: lineTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "https://line.example/api/usage/token/", req.URL.String())
		require.Equal(t, http.MethodGet, req.Method)
		require.Nil(t, req.Body)
		require.Equal(t, "Bearer demo-line-1234", req.Header.Get("Authorization"))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sampleTokenQuota))}, nil
	})}}
	input := LineInput{LineSettings: LineSettings{Name: "A", Endpoint: "https://line.example/v1", Cost: decimal.NewFromInt(2), Sale: decimal.NewFromInt(3)}, Key: "demo-line-1234"}
	preview, err := s.Configure(ctx, 42, input, false)
	require.NoError(t, err)
	require.Nil(t, r.line)
	require.Equal(t, "11.4", preview.Remaining.String())
	_, err = s.Configure(ctx, 42, input, true)
	require.NoError(t, err)
	require.Equal(t, "1234", r.line.KeyTail)
	require.NotEqual(t, input.Key, r.line.EncryptedKey)
	input.LineID = r.line.ID
	input.Revision = r.line.Revision
	input.Key = ""
	_, err = s.Configure(ctx, 42, input, false)
	require.NoError(t, err)
	input.Endpoint = "https://other.example"
	_, err = s.Configure(ctx, 42, input, false)
	require.ErrorIs(t, err, errLineConfig)
	require.Equal(t, 3, calls)
	for _, endpoint := range []string{"http://line.example", "https://name@line.example", "https://line.example/?key=value", "https://line.example/private", "https://localhost"} {
		_, err = lineEndpoint(endpoint)
		require.ErrorIs(t, err, errLineConfig)
	}
	other, err := s.Mine(ctx, 43)
	require.NoError(t, err)
	require.Empty(t, other)
	r.line.Enabled = false
	disabled, err := s.Mine(ctx, 42)
	require.NoError(t, err)
	require.Empty(t, disabled)
	require.Equal(t, 3, calls)
}

func TestDedicatedLineMineListsEachLineAndEstimatesFromItsPrice(t *testing.T) {
	now := time.Now()
	r := &lineTestRepo{
		line: &DedicatedLine{ID: 11, UserID: 42, Enabled: true, CheckedAt: &now,
			LineSettings: LineSettings{Cost: decimal.NewFromInt(1), Sale: decimal.NewFromInt(4)}, Quota: LineQuota{Available: 1200000}},
		extraLines: []*DedicatedLine{
			{ID: 12, UserID: 42, Enabled: true, CheckedAt: &now,
				LineSettings: LineSettings{Cost: decimal.RequireFromString("0.25"), Sale: decimal.RequireFromString("0.7")}, Quota: LineQuota{Available: 500000}},
			{ID: 13, UserID: 42, Enabled: false},
			{ID: 14, UserID: 43, Enabled: true},
			{ID: 15, UserID: 42, Enabled: true, CheckedAt: &now,
				LineSettings:       LineSettings{BillingMode: DedicatedLineBillingRunpay, SettlementCycle: DedicatedLineSettlementWeekly, Cost: decimal.NewFromInt(2), Sale: decimal.NewFromInt(3)},
				BillingPeriodStart: &now, BillingPeriodUsed: 1000000,
				BillingCost: decimal.NewFromInt(2), BillingSale: decimal.NewFromInt(3),
				KeyTail: "A9b2", EncryptedKey: "secret", KeyDigest: "private-digest", Quota: LineQuota{Used: 9500000, Available: 999999}},
		},
	}
	s := DedicatedLineService{repo: r}
	lines, err := s.Mine(context.Background(), 42)
	require.NoError(t, err)
	require.Len(t, lines, 3)
	require.EqualValues(t, 11, lines[0].ID)
	require.Equal(t, "4", lines[0].SalePrice.String())
	require.Equal(t, "2", lines[0].Estimated.String())
	require.EqualValues(t, 12, lines[1].ID)
	require.Equal(t, "0.7", lines[1].SalePrice.String())
	require.Equal(t, "4", lines[1].Estimated.String())
	runpay := lines[2]
	require.EqualValues(t, 15, runpay.ID)
	require.Equal(t, DedicatedLineBillingRunpay, runpay.BillingMode)
	require.Equal(t, DedicatedLineSettlementWeekly, runpay.SettlementCycle)
	require.Equal(t, "3", runpay.UsedAmount.String())
	require.Equal(t, "1", runpay.GeneratedCount.String())
	require.Nil(t, runpay.Quota)
	require.Nil(t, runpay.Balance)
	require.Equal(t, "A9b2", runpay.KeyTail)
	runpayJSON, err := json.Marshal(runpay)
	require.NoError(t, err)
	require.Contains(t, string(runpayJSON), `"key_tail":"A9b2"`)
	for _, hidden := range []string{"balance", "quota", "remaining", "private-digest", "secret", "endpoint", "cost_price"} {
		require.NotContains(t, string(runpayJSON), hidden)
	}
}

func TestDedicatedLineBillingSummarySeparatesCurrentAndPreviousKeys(t *testing.T) {
	settings := LineSettings{BillingMode: DedicatedLineBillingRunpay, Revision: 7}
	r := &lineTestRepo{
		extraLines: []*DedicatedLine{
			{ID: 15, UserID: 42, Enabled: true, KeyDigest: "digest-current", KeyTail: "abcd", LineSettings: settings},
			{ID: 16, UserID: 42, Enabled: true, KeyDigest: "digest-second", KeyTail: "abcd", LineSettings: settings},
			{ID: 17, UserID: 42, Enabled: true, KeyDigest: "digest-empty", LineSettings: settings},
			{ID: 18, UserID: 42, Enabled: false, KeyDigest: "digest-disabled", LineSettings: settings},
			{ID: 19, UserID: 42, Enabled: true, LineSettings: LineSettings{BillingMode: DedicatedLineBillingQuota}},
		},
		unpaidBills: []RunpayKeyBills{
			{LineID: 15, KeyDigest: "digest-current", KeyTail: "abcd", UnpaidPeriods: 2},
			{LineID: 16, KeyDigest: "digest-second", KeyTail: "abcd", UnpaidPeriods: 3},
			{LineID: 15, KeyDigest: "digest-old", KeyTail: "abcd", Name: "Previous", UnpaidPeriods: 1},
			{LineID: 18, KeyDigest: "digest-disabled", KeyTail: "efgh", Name: "Disabled", UnpaidPeriods: 4},
		},
	}
	s := DedicatedLineService{repo: r}
	summary, err := s.BillingSummary(context.Background(), 42)
	require.NoError(t, err)
	require.EqualValues(t, 10, summary.UnpaidPeriods)
	require.True(t, summary.HasRunpay)
	require.Equal(t, map[int64]RunpayLineCount{
		15: {Revision: 7, UnpaidPeriods: 2},
		16: {Revision: 7, UnpaidPeriods: 3},
		17: {Revision: 7, UnpaidPeriods: 0},
	}, summary.ByLine)
	require.Equal(t, r.unpaidBills[2:], summary.PreviousKeys)
	data, err := json.Marshal(summary)
	require.NoError(t, err)
	require.NotContains(t, string(data), "digest")
	require.NotContains(t, string(data), "balance")
}

func TestDedicatedLineMonitorSkipsQuotaBalanceEmailForRunpay(t *testing.T) {
	now := time.Now()
	repo := &lineTestRepo{line: &DedicatedLine{
		ID: 25, UserID: 42, Enabled: true, CheckedAt: &now,
		LineSettings: LineSettings{BillingMode: DedicatedLineBillingRunpay},
		Quota:        LineQuota{Granted: 100, Used: 99, Available: 1},
	}}
	service := DedicatedLineService{repo: repo}
	require.NoError(t, service.monitor(context.Background(), 25))
	require.Zero(t, repo.lineNotifyCalls)
}

func TestDedicatedLineEstimatedImages(t *testing.T) {
	now := time.Now()
	for _, tt := range []struct {
		name, cost, want string
		available        int64
	}{
		{"fractional image", "2", "3", 3800000},
		{"empty", "0.01", "0", 0},
		{"just below one image", "0.00000003", "66", 1},
		{"large count remains exact", "0.00000001", "1844674407370955161400", 9223372036854775807},
	} {
		t.Run(tt.name, func(t *testing.T) {
			line := DedicatedLine{Enabled: true, CheckedAt: &now,
				LineSettings: LineSettings{Cost: decimal.RequireFromString(tt.cost), Sale: decimal.NewFromInt(3)},
				Quota:        LineQuota{Available: tt.available}}
			view := line.userView()
			require.NotNil(t, view.Estimated)
			require.Equal(t, tt.want, view.Estimated.String())
			data, err := json.Marshal(view)
			require.NoError(t, err)
			require.Contains(t, string(data), `"estimated_count":"`+tt.want+`"`)
			line.CheckedAt = nil
			require.Nil(t, line.userView().Estimated)
			line.CheckedAt = &now
			line.Quota.Unlimited = true
			require.Nil(t, line.userView().Estimated)
		})
	}
}

func TestDedicatedLineExhaustionMail(t *testing.T) {
	now := time.Now()
	r := &lineTestRepo{line: &DedicatedLine{ID: 9, UserID: 9, Enabled: true, CheckedAt: &now, KeyTail: "1234", LineSettings: LineSettings{Name: "<example>"}}}
	mails := 0
	s := DedicatedLineService{repo: r, settings: lineAlertSettings(), sendEmail: func(_ context.Context, to, subject, body string) error {
		require.Equal(t, "ops@example.test", to)
		require.Contains(t, subject, "已用尽")
		require.Contains(t, body, "1234")
		require.Contains(t, body, "&lt;example&gt;")
		require.Contains(t, body, "$0.00")
		require.Contains(t, body, "检测时间")
		require.NotContains(t, body, "站内冻结金额")
		mails++
		if mails == 1 {
			return errors.New("mail unavailable")
		}
		return nil
	}}
	ctx := context.Background()
	r.line.Failed = true
	require.NoError(t, s.monitor(ctx, 9))
	require.Zero(t, mails)
	r.line.Failed = false
	r.line.ExhaustedAt = &now
	require.Error(t, s.monitor(ctx, 9))
	require.False(t, r.notified[r.line.ID])
	delete(r.claimed, r.line.ID) // simulate expiry of the failed delivery lease
	r.line.Failed = true         // later query failure must not erase confirmed exhaustion
	require.NoError(t, s.monitor(ctx, 9))
	require.True(t, r.notified[r.line.ID])
	require.NoError(t, s.monitor(ctx, 9))
	require.Equal(t, 2, mails)
}

func TestDedicatedLineTransferEmailRetriesAndIncludesUSDAndUnits(t *testing.T) {
	r := &lineTestRepo{line: &DedicatedLine{Latest: &LineTransfer{
		ID: 71, UserID: 9, Email: "customer@example.test", Amount: decimal.RequireFromString("687.50"),
		CostUnits: 98214286, Name: "A & B", KeyTail: "7jX8", Status: "pending", CreatedAt: time.Now(),
	}}}
	mails := 0
	s := DedicatedLineService{
		repo:     r,
		settings: lineAlertSettings(),
		sendEmail: func(_ context.Context, to, subject, body string) error {
			require.Equal(t, "ops@example.test", to)
			require.Equal(t, "专线余额转移申请 #71 待处理", subject)
			require.Contains(t, body, "customer@example.test")
			require.Contains(t, body, "#71")
			require.Contains(t, body, "$687.50 USD")
			require.Contains(t, body, "$196.43")
			require.Contains(t, body, "98,214,286")
			require.Contains(t, body, "A &amp; B")
			require.Contains(t, body, "7jX8")
			require.Contains(t, body, "Example Site")
			require.Contains(t, body, `href="https://example.test/admin/users"`)
			require.Contains(t, body, "确认已转移")
			mails++
			if mails == 1 {
				return errors.New("mail unavailable")
			}
			return nil
		},
	}
	transfer := r.line.Latest
	require.Error(t, s.notifyTransferRequest(context.Background(), transfer))
	require.False(t, r.transferNotified)
	r.transferClaimed = false
	require.NoError(t, s.notifyTransferRequest(context.Background(), transfer))
	require.True(t, r.transferNotified)
	require.NoError(t, s.notifyTransferRequest(context.Background(), transfer))
	require.Equal(t, 2, mails)
}

func TestDedicatedLineAlertRequiresEnabledOpsRecipients(t *testing.T) {
	for _, raw := range []string{
		"", "{", `{"alert":{"enabled":false,"recipients":["off@example.test"]}}`,
		`{"alert":{"enabled":true,"recipients":[" "]}, "report":{"enabled":true,"recipients":["other@example.test"]}}`,
	} {
		settings := lineAlertSettings()
		settings.values[SettingKeyOpsEmailNotificationConfig] = raw
		r := &lineTestRepo{}
		s := DedicatedLineService{repo: r, settings: settings, sendEmail: func(context.Context, string, string, string) error {
			t.Fatal("no fallback or report recipient should receive the alert")
			return nil
		}}
		now := time.Now()
		require.Error(t, s.notifyTransferRequest(context.Background(), &LineTransfer{ID: 71}))
		require.Error(t, s.alert(context.Background(), &DedicatedLine{ExhaustedAt: &now}))
		require.False(t, r.transferNotified)
		require.Empty(t, r.notified)
	}
}

func TestDedicatedLineAlertUsesCurrentRecipientsAndSendsSeparately(t *testing.T) {
	settings := lineAlertSettings()
	settings.values[SettingKeyOpsEmailNotificationConfig] = `{"alert":{"enabled":true,"recipients":["first@example.test","second@example.test"," FIRST@example.test "]}}`
	r := &lineTestRepo{}
	var sent []string
	s := DedicatedLineService{repo: r, settings: settings, sendEmail: func(_ context.Context, to, _, body string) error {
		sent = append(sent, to)
		require.NotContains(t, body, "first@example.test")
		if to == "first@example.test" {
			return errors.New("SMTP recipient rejected")
		}
		return nil
	}}
	ctx := context.Background()
	transfer := &LineTransfer{ID: 1}
	require.NoError(t, s.notifyTransferRequest(ctx, transfer))
	require.True(t, r.transferNotified)
	require.NoError(t, s.notifyTransferRequest(ctx, transfer))
	settings.values[SettingKeyOpsEmailNotificationConfig] = `{"alert":{"enabled":true,"recipients":["updated@example.test"]}}`
	now := time.Now()
	require.NoError(t, s.alert(ctx, &DedicatedLine{ExhaustedAt: &now}))
	require.Equal(t, []string{"first@example.test", "second@example.test", "updated@example.test"}, sent)
}

func TestDedicatedLineAlertEscapesDetailsAndOmitsUnsafeLinks(t *testing.T) {
	mail := transferAlertMail(&LineTransfer{
		ID: 1, Name: "<b>line</b>", KeyTail: "<&42", Email: "<img>@example.test",
		Amount: decimal.RequireFromString("0.00001234"), CostUnits: 1,
	})
	for _, raw := range []string{"", "javascript:alert(1)", "https://admin@untrusted.test", "https://example.test/?token=secret"} {
		body, err := mail.render(map[string]string{SettingKeySiteName: "<script>", SettingKeyFrontendURL: raw})
		require.NoError(t, err)
		require.NotContains(t, body, "href=")
		require.NotContains(t, body, "<script>")
		require.Contains(t, body, "&lt;img&gt;@example.test")
		require.Contains(t, body, "&lt;&amp;42")
		require.Contains(t, body, "$0.00001234 USD")
		require.Contains(t, body, "专线转移申请")
	}
}

func TestDedicatedLineTransferQueuesNotificationAfterSuccessfulFreeze(t *testing.T) {
	r := &lineTestRepo{}
	wake := make(chan struct{}, 1)
	s := DedicatedLineService{repo: r, users: &UserService{}, transferNotifyWake: wake}
	require.NoError(t, s.Transfer(context.Background(), 9, 4, 3, decimal.NewFromInt(5)))
	select {
	case <-wake:
	default:
		t.Fatal("expected transfer submission to wake the email worker")
	}
}

func TestDedicatedLineNotificationWorkerDoesNotBlockQuotaMonitor(t *testing.T) {
	r := &lineTestRepo{
		notificationStart: make(chan struct{}, 1),
		notificationBlock: make(chan struct{}),
		monitorDue:        make(chan struct{}, 1),
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &DedicatedLineService{
		repo:               r,
		done:               make(chan struct{}),
		transferNotifyDone: make(chan struct{}),
		transferNotifyWake: make(chan struct{}, 1),
	}
	go s.run(ctx)
	go s.runTransferNotifications(ctx)
	defer cancel()

	select {
	case <-r.notificationStart:
	case <-time.After(time.Second):
		t.Fatal("notification worker did not start")
	}
	select {
	case <-r.monitorDue:
	case <-time.After(time.Second):
		t.Fatal("blocked notification worker prevented quota monitoring")
	}
	cancel()
	<-s.done
	<-s.transferNotifyDone
}
