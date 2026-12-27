//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func runpayCounterFixture(t *testing.T) (service.DedicatedLineRepository, *service.DedicatedLine) {
	t.Helper()
	_, repo, line, _ := usageFixture(t)
	t.Cleanup(func() {
		_, err := integrationDB.Exec("DELETE FROM dedicated_line_bills WHERE user_id=$1", line.UserID)
		require.NoError(t, err)
	})
	line.BillingMode = service.DedicatedLineBillingRunpay
	line.SettlementCycle = service.DedicatedLineSettlementWeekly
	line.Cost, line.Sale = decimal.New(2, -3), decimal.New(3, -3)
	return repo, line
}

func saveRunpayCounter(t *testing.T, repo service.DedicatedLineRepository, line *service.DedicatedLine, used int64) *service.DedicatedLine {
	t.Helper()
	line.Quota = service.LineQuota{Used: used, Unlimited: true}
	require.NoError(t, repo.Save(t.Context(), line))
	current, err := repo.Get(t.Context(), line.ID)
	require.NoError(t, err)
	require.NotNil(t, current)
	return current
}

func TestDedicatedLineRunpayCounterRegression(t *testing.T) {
	ctx := t.Context()
	repo, line := runpayCounterFixture(t)
	line = saveRunpayCounter(t, repo, line, 0)
	observe := func(readings ...int64) {
		t.Helper()
		for _, used := range readings {
			require.NoError(t, repo.RecordCheck(ctx, line, &service.LineQuota{Used: used, Unlimited: true}))
		}
		current, err := repo.Get(ctx, line.ID)
		require.NoError(t, err)
		require.NotNil(t, current)
		line = current
	}

	// Replayed, stale and zero readings must not move the billing baseline back.
	observe(8_313_500, 8_300_000, 0, 8_313_500, 8_313_500, 8_310_000)
	require.EqualValues(t, 8_313_500, line.BillingPeriodUsed)
	require.EqualValues(t, 8_313_500, line.Quota.Used)
	boundary, ok := service.NextDedicatedLineBillingBoundary(*line.BillingPeriodStart, line.SettlementCycle)
	require.True(t, ok)
	bill, err := repo.RecordRunpayBilling(ctx, line.ID, line.Revision, boundary)
	require.NoError(t, err)
	require.NotNil(t, bill)
	require.EqualValues(t, 8_313_500, bill.UsedUnits)
	require.Equal(t, "24.9405", bill.Amount.String())

	// A new period clears the charge, but recovery to the previous peak is free.
	observe(8_311_000, 8_313_500, 8_320_500)
	require.EqualValues(t, 7_000, line.BillingPeriodUsed)
	line.Name = "Renamed"
	line = saveRunpayCounter(t, repo, line, 8_300_000)
	require.EqualValues(t, 8_320_500, line.Quota.Used)
	require.EqualValues(t, 7_000, line.BillingPeriodUsed)
	observe(8_320_500, 8_322_500)
	require.EqualValues(t, 9_000, line.BillingPeriodUsed)
}

func TestDedicatedLineRunpayCounterOnReconfiguration(t *testing.T) {
	ctx := t.Context()
	repo, line := runpayCounterFixture(t)
	line = saveRunpayCounter(t, repo, line, 1000)
	line = saveRunpayCounter(t, repo, line, 1500)
	line.SettlementCycle = service.DedicatedLineSettlementDaily
	line = saveRunpayCounter(t, repo, line, 1100)
	page, err := repo.ListRunpayBills(ctx, line.UserID, 1, 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.EqualValues(t, 500, page.Items[0].UsedUnits)
	require.Zero(t, line.BillingPeriodUsed)
	require.EqualValues(t, 1500, line.Quota.Used)
	line = saveRunpayCounter(t, repo, line, 1500)
	require.Zero(t, line.BillingPeriodUsed)

	// A new source can have a much smaller starting counter.
	previous := *line
	line.KeyDigest = uuid.NewString()
	line = saveRunpayCounter(t, repo, line, 50)
	require.EqualValues(t, 50, line.Quota.Used)
	require.NoError(t, repo.RecordCheck(ctx, &previous, &service.LineQuota{Used: 2000, Unlimited: true}))
	line = saveRunpayCounter(t, repo, line, 60)
	require.EqualValues(t, 10, line.BillingPeriodUsed)
	line.Endpoint = "https://other.example.test"
	line = saveRunpayCounter(t, repo, line, 20)
	require.EqualValues(t, 20, line.Quota.Used)
	require.Zero(t, line.BillingPeriodUsed)
	line = saveRunpayCounter(t, repo, line, 35)
	line.BillingMode = service.DedicatedLineBillingQuota
	line = saveRunpayCounter(t, repo, line, 30)
	require.EqualValues(t, 30, line.Quota.Used)
	require.Zero(t, line.BillingPeriodUsed)
	page, err = repo.ListRunpayBills(ctx, line.UserID, 1, 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 3)
	require.EqualValues(t, 15, page.Items[0].UsedUnits)
	require.EqualValues(t, 10, page.Items[1].UsedUnits)
}

func TestDedicatedLineRunpayCounterAfterReenable(t *testing.T) {
	ctx := t.Context()
	repo, line := runpayCounterFixture(t)
	line = saveRunpayCounter(t, repo, line, 1000)
	line = saveRunpayCounter(t, repo, line, 1500)
	require.NoError(t, repo.Disable(ctx, line.UserID, line.ID, line.Revision))
	line, err := repo.Get(ctx, line.ID)
	require.NoError(t, err)
	require.NotNil(t, line)
	require.False(t, line.Enabled)

	// Re-enabling starts a new period without rebilling the previous peak.
	line = saveRunpayCounter(t, repo, line, 1100)
	line = saveRunpayCounter(t, repo, line, 1500)
	require.Zero(t, line.BillingPeriodUsed)
	line = saveRunpayCounter(t, repo, line, 1550)
	require.EqualValues(t, 50, line.BillingPeriodUsed)

	// A higher reading at reactivation establishes a new baseline, even if
	// the cycle changes. Usage during the disabled interval is not billable.
	require.NoError(t, repo.Disable(ctx, line.UserID, line.ID, line.Revision))
	line, err = repo.Get(ctx, line.ID)
	require.NoError(t, err)
	require.NotNil(t, line)
	line.SettlementCycle = service.DedicatedLineSettlementDaily
	line = saveRunpayCounter(t, repo, line, 2000)
	require.Zero(t, line.BillingPeriodUsed)
	require.EqualValues(t, 2000, line.Quota.Used)
	page, err := repo.ListRunpayBills(ctx, line.UserID, 1, 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.EqualValues(t, 50, page.Items[0].UsedUnits)
	require.EqualValues(t, 500, page.Items[1].UsedUnits)
}

func TestDedicatedLineRunpayBillingAndSettlement(t *testing.T) {
	ctx := context.Background()
	user := mustCreateUser(t, testEntClient(t), &service.User{Email: uuid.NewString() + "@example.test"})
	admin := mustCreateUser(t, testEntClient(t), &service.User{Role: service.RoleAdmin})
	repo := NewDedicatedLineRepository(integrationDB)
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(ctx, "DELETE FROM dedicated_line_bills WHERE user_id=$1", user.ID)
		_, _ = integrationDB.ExecContext(ctx, "DELETE FROM dedicated_line_transfers WHERE user_id=$1", user.ID)
		_, _ = integrationDB.ExecContext(ctx, "DELETE FROM dedicated_lines WHERE user_id=$1", user.ID)
		_, _ = integrationDB.ExecContext(ctx, "DELETE FROM users WHERE id IN ($1,$2)", user.ID, admin.ID)
	})

	line := &service.DedicatedLine{
		UserID: user.ID, KeyDigest: uuid.NewString(), KeyTail: "abcd", EncryptedKey: "encrypted",
		LineSettings: service.LineSettings{
			Name: "Runpay test", Endpoint: "https://line.example/api/usage/token/",
			Cost: decimal.NewFromInt(2), Sale: decimal.NewFromInt(3),
			BillingMode: service.DedicatedLineBillingRunpay, SettlementCycle: service.DedicatedLineSettlementDaily,
		},
		Quota: service.LineQuota{Granted: 5000000, Used: 1000, Available: 4999000},
	}
	require.NoError(t, repo.Save(ctx, line))

	lines, err := repo.List(ctx, user.ID)
	require.NoError(t, err)
	require.Len(t, lines, 1)
	line = lines[0]
	require.NotZero(t, line.ID)
	require.EqualValues(t, 1, line.Revision)
	require.Equal(t, service.DedicatedLineBillingRunpay, lines[0].BillingMode)
	require.NotNil(t, lines[0].BillingPeriodStart)
	start := *lines[0].BillingPeriodStart
	boundary, ok := service.NextDedicatedLineBillingBoundary(start, service.DedicatedLineSettlementDaily)
	require.True(t, ok)

	line.Quota.Used = 1001000
	line.Quota.Available = 3999000
	require.NoError(t, repo.RecordCheck(ctx, line, &line.Quota))
	bill, err := repo.RecordRunpayBilling(ctx, line.ID, line.Revision, boundary.Add(time.Minute))
	require.NoError(t, err)
	require.NotNil(t, bill)
	require.EqualValues(t, 1000000, bill.UsedUnits)
	require.Equal(t, "3", bill.Amount.String())
	require.Equal(t, service.DedicatedLineSettlementDaily, bill.Cycle)
	require.False(t, bill.ReviewRequired)

	groups, err := repo.UnpaidRunpayBillsByKey(ctx, user.ID)
	require.NoError(t, err)
	require.Len(t, groups, 1)
	require.Equal(t, line.ID, groups[0].LineID)
	require.Equal(t, line.KeyDigest, groups[0].KeyDigest)
	require.EqualValues(t, 1, groups[0].UnpaidPeriods)
	page, err := repo.ListRunpayBills(ctx, user.ID, 1, 20)
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Total)
	require.Equal(t, bill.ID, page.Items[0].ID)

	claim, err := repo.ClaimRunpayBillNotification(ctx, bill.ID, "user")
	require.NoError(t, err)
	require.True(t, claim)
	require.NoError(t, repo.MarkRunpayBillNotified(ctx, bill.ID, "user"))
	claim, err = repo.ClaimRunpayBillNotification(ctx, bill.ID, "admin")
	require.NoError(t, err)
	require.True(t, claim)
	require.NoError(t, repo.MarkRunpayBillNotified(ctx, bill.ID, "admin"))
	notifications, err := repo.DueRunpayBillNotifications(ctx)
	require.NoError(t, err)
	require.Empty(t, notifications)

	require.NoError(t, repo.SettleRunpayBill(ctx, user.ID, bill.ID, admin.ID, 0))
	require.NoError(t, repo.SettleRunpayBill(ctx, user.ID, bill.ID, admin.ID, 0))
	groups, err = repo.UnpaidRunpayBillsByKey(ctx, user.ID)
	require.NoError(t, err)
	require.Empty(t, groups)

	lines, err = repo.List(ctx, user.ID)
	require.NoError(t, err)
	line = lines[0]
	line.Sale = decimal.NewFromInt(4)
	require.NoError(t, repo.Save(ctx, line))
	lines, err = repo.List(ctx, user.ID)
	require.NoError(t, err)
	line = lines[0]
	line.Quota.Used = 2001000
	line.Quota.Available = 2999000
	require.NoError(t, repo.RecordCheck(ctx, line, &line.Quota))
	secondBoundary, ok := service.NextDedicatedLineBillingBoundary(*line.BillingPeriodStart, line.SettlementCycle)
	require.True(t, ok)
	secondBill, err := repo.RecordRunpayBilling(ctx, line.ID, line.Revision, secondBoundary.Add(time.Minute))
	require.NoError(t, err)
	require.NotNil(t, secondBill)
	require.EqualValues(t, 1000000, secondBill.UsedUnits)
	// Price changes take effect on the next full billing period.
	require.Equal(t, "3", secondBill.Amount.String())

	secondLine := &service.DedicatedLine{
		UserID: user.ID, KeyDigest: uuid.NewString(), KeyTail: "efgh", EncryptedKey: "other-encrypted",
		LineSettings: service.LineSettings{
			Name: "Second runpay key", Endpoint: "https://line.example/api/usage/token/",
			Cost: decimal.NewFromInt(1), Sale: decimal.NewFromInt(2),
			BillingMode: service.DedicatedLineBillingRunpay, SettlementCycle: service.DedicatedLineSettlementWeekly,
		},
		Quota: service.LineQuota{Granted: 5000000, Used: 5000, Available: 4995000},
	}
	require.NoError(t, repo.Save(ctx, secondLine))
	lines, err = repo.List(ctx, user.ID)
	require.NoError(t, err)
	for _, candidate := range lines {
		if candidate.KeyTail == "efgh" {
			secondLine = candidate
		}
	}
	require.NotZero(t, secondLine.ID)
	secondLine.Quota.Used = 505000
	secondLine.Quota.Available = 4495000
	require.NoError(t, repo.RecordCheck(ctx, secondLine, &secondLine.Quota))
	weeklyBoundary, ok := service.NextDedicatedLineBillingBoundary(*secondLine.BillingPeriodStart, service.DedicatedLineSettlementWeekly)
	require.True(t, ok)
	weeklyBill, err := repo.RecordRunpayBilling(ctx, secondLine.ID, secondLine.Revision, weeklyBoundary.Add(time.Minute))
	require.NoError(t, err)
	require.NotNil(t, weeklyBill)
	require.Equal(t, service.DedicatedLineSettlementWeekly, weeklyBill.Cycle)
	require.Equal(t, "2", weeklyBill.Amount.String())
	groups, err = repo.UnpaidRunpayBillsByKey(ctx, user.ID)
	require.NoError(t, err)
	require.Len(t, groups, 2)
	require.Equal(t, line.ID, groups[0].LineID)
	require.Equal(t, secondLine.ID, groups[1].LineID)
	require.EqualValues(t, 1, groups[0].UnpaidPeriods)
	require.EqualValues(t, 1, groups[1].UnpaidPeriods)

	// Another period belongs only to the weekly key, even after a rename.
	secondLine, err = repo.Get(ctx, secondLine.ID)
	require.NoError(t, err)
	secondLine.Name = "Renamed"
	secondLine.Quota.Used += 500000
	secondLine.Quota.Available -= 500000
	require.NoError(t, repo.Save(ctx, secondLine))
	latest, err := repo.RecordRunpayBilling(ctx, secondLine.ID, secondLine.Revision+1, weeklyBoundary.AddDate(0, 0, 7))
	require.NoError(t, err)
	require.NotNil(t, latest)
	groups, err = repo.UnpaidRunpayBillsByKey(ctx, user.ID)
	require.NoError(t, err)
	require.Len(t, groups, 2)
	require.EqualValues(t, 1, groups[0].UnpaidPeriods)
	require.EqualValues(t, 2, groups[1].UnpaidPeriods)
	require.Equal(t, "Renamed", groups[1].Name)
	require.Equal(t, latest.ID, groups[1].AnchorBillID)
	q := service.UserRunpayBillQuery{LineID: secondLine.ID, Revision: secondLine.Revision + 1, Status: "unpaid", Page: 1, PageSize: 1}
	myBills, err := repo.ListUserRunpayBills(ctx, user.ID, q)
	require.NoError(t, err)
	require.EqualValues(t, 2, myBills.Total)
	require.Len(t, myBills.Items, 1)
	require.Equal(t, latest.ID, myBills.Items[0].ID)
	require.True(t, latest.Amount.Equal(myBills.Items[0].Amount))
	require.True(t, latest.PeriodEnd.Equal(myBills.Items[0].PeriodEnd))
	q.Page++
	myBills, err = repo.ListUserRunpayBills(ctx, user.ID, q)
	require.NoError(t, err)
	require.Len(t, myBills.Items, 1)
	require.Equal(t, weeklyBill.ID, myBills.Items[0].ID)
	_, err = repo.ListUserRunpayBills(ctx, admin.ID, q)
	require.ErrorIs(t, err, service.ErrLineUnavailable)
	other, err := repo.UnpaidRunpayBillsByKey(ctx, admin.ID)
	require.NoError(t, err)
	require.Empty(t, other)
	require.NoError(t, repo.SettleRunpayBill(ctx, user.ID, weeklyBill.ID, admin.ID, 0))
	groups, err = repo.UnpaidRunpayBillsByKey(ctx, user.ID)
	require.NoError(t, err)
	require.Len(t, groups, 2)
	require.EqualValues(t, 1, groups[0].UnpaidPeriods)
	require.EqualValues(t, 1, groups[1].UnpaidPeriods)

	// Replacing a key with the same tail invalidates the old revision. Its bill
	// reference must still select just the previous key, even after settlement.
	secondLine, err = repo.Get(ctx, secondLine.ID)
	require.NoError(t, err)
	secondLine.KeyDigest = uuid.NewString()
	require.NoError(t, repo.Save(ctx, secondLine))
	q.Page = 1
	_, err = repo.ListUserRunpayBills(ctx, user.ID, q)
	require.ErrorIs(t, err, service.ErrLineUnavailable)
	q.Revision++
	myBills, err = repo.ListUserRunpayBills(ctx, user.ID, q)
	require.NoError(t, err)
	require.Zero(t, myBills.Total)
	require.Empty(t, myBills.Items)
	q.Revision, q.AnchorBillID = 0, groups[1].AnchorBillID
	myBills, err = repo.ListUserRunpayBills(ctx, user.ID, q)
	require.NoError(t, err)
	require.EqualValues(t, 1, myBills.Total)
	require.Equal(t, latest.ID, myBills.Items[0].ID)
	_, err = repo.ListUserRunpayBills(ctx, admin.ID, q)
	require.ErrorIs(t, err, service.ErrLineUnavailable)
	require.NoError(t, repo.SettleRunpayBill(ctx, user.ID, latest.ID, admin.ID, 0))
	q.Status = "paid"
	myBills, err = repo.ListUserRunpayBills(ctx, user.ID, q)
	require.NoError(t, err)
	require.EqualValues(t, 2, myBills.Total)
	require.Equal(t, latest.ID, myBills.Items[0].ID)
	require.Equal(t, "paid", myBills.Items[0].Status)
	q.LineID = line.ID
	_, err = repo.ListUserRunpayBills(ctx, user.ID, q)
	require.ErrorIs(t, err, service.ErrLineUnavailable)
}
