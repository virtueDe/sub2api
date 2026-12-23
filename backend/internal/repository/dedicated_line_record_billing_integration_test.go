//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestDedicatedLineRecordBilling(t *testing.T) {
	s, r, l, admin := usageFixture(t)
	ctx := context.Background()
	t.Cleanup(func() {
		_, err := integrationDB.Exec("DELETE FROM dedicated_line_bills WHERE user_id=$1", l.UserID)
		require.NoError(t, err)
	})
	cost, a, b := decimal.RequireFromString("0.0101234"), decimal.RequireFromString("0.02"), decimal.RequireFromString("0.05")
	l.ModelPrices = []service.LineModelPrice{{Model: "A", Cost: &cost, Sale: &a}, {Model: "B", Cost: &cost, Sale: &b}}
	l.BillingMode, l.SettlementCycle, l.SettlementMethod = "runpay", "daily", "records"
	require.NoError(t, r.Save(ctx, l))
	l, err := r.Get(ctx, l.ID)
	require.NoError(t, err)
	require.Len(t, l.ModelPrices, 2)
	require.True(t, l.BillsFromRecords())
	l.Quota.Used = 50000000
	require.NoError(t, r.RecordCheck(ctx, l, &l.Quota))
	quotaBill, err := r.RecordRunpayBilling(ctx, l.ID, l.Revision, time.Now().Add(48*time.Hour))
	require.NoError(t, err)
	require.Nil(t, quotaBill)
	today := time.Now().In(time.FixedZone("Shanghai", 8*3600))
	day := func(days int) string { return today.AddDate(0, 0, days).Format(time.DateOnly) }
	row := func(days int, model, id string) string {
		return fmt.Sprintf("%s 00:00:00,消耗,demo,g,%s,否,900,200,0,0,999,2s,127.0.0.1,%s,生成数量 20\n", day(days), model, id)
	}
	upload := func(rows ...string) service.LineUsageUpload {
		return service.LineUsageUpload{AdminID: admin, UserID: l.UserID, LineID: l.ID, Revision: l.Revision, Start: day(-5) + " 00:00:00", End: day(0) + " 23:59:59",
			File: []byte("时间,类型,令牌,分组,模型,流,输入 Token,输出 Token,缓存读取,缓存写入,费用,耗时,IP,请求 ID,详情\n" + strings.Join(rows, ""))}
	}
	preview := func(in service.LineUsageUpload) service.LineUsageUpload {
		v, err := s.PreviewUsage(ctx, in)
		require.NoError(t, err)
		in.PreviewToken = v.PreviewToken
		return in
	}
	_, err = s.PreviewUsage(ctx, upload(row(0, "not-priced", "missing")))
	require.ErrorContains(t, err, "not-priced")
	in := upload(row(0, "A", "a1"), row(0, "A", "a2"), row(0, "B", "b1"), row(-1, "B", "b2"))
	v, err := s.PreviewUsage(ctx, in)
	require.NoError(t, err)
	require.Len(t, v.BillingPeriods, 2)
	require.Equal(t, "0.09", v.BillingPeriods[0].Amount.String())
	require.Equal(t, "0.05", v.BillingPeriods[1].Amount.String())
	page, err := r.ListRunpayBills(ctx, l.UserID, 1, 20)
	require.NoError(t, err)
	require.Empty(t, page.Items)
	in.PreviewToken = v.PreviewToken
	_, err = s.ImportUsage(ctx, in)
	require.NoError(t, err)
	_, err = s.ImportUsage(ctx, in)
	require.ErrorIs(t, err, service.ErrLineUsageDuplicate)
	first, err := r.ListRunpayBills(ctx, l.UserID, 1, 20)
	require.NoError(t, err)
	require.Len(t, first.Items, 2)
	bill := first.Items[0]
	require.Equal(t, "0.09", bill.Amount.String())
	require.EqualValues(t, 3, bill.UsageCount)
	require.True(t, bill.ModelItems[0].Cost.Equal(cost))
	require.Equal(t, "records", bill.SettlementMethod)
	userQuery := service.UserRunpayBillQuery{LineID: l.ID, Revision: l.Revision, Page: 1, PageSize: 20, Status: "unpaid"}
	userBills, err := s.UserRunpayBills(ctx, l.UserID, userQuery)
	require.NoError(t, err)
	require.Len(t, userBills.Items[0].ModelItems, 2)
	views, err := s.Mine(ctx, l.UserID)
	require.NoError(t, err)
	require.EqualValues(t, 3, *views[0].UsageCount)
	require.Equal(t, "0.09", views[0].UsedAmount.String())
	require.Nil(t, views[0].GeneratedCount)
	data, err := json.Marshal([]any{views, userBills})
	require.NoError(t, err)
	require.NotContains(t, string(data), "cost_price")
	require.NotContains(t, string(data), cost.String())
	require.NotContains(t, string(data), "balance")
	require.Contains(t, string(data), `"model":"B"`)

	add := preview(upload(row(0, "A", "a3"), row(0, "B", "b3")))
	_, err = s.ImportUsage(ctx, add)
	require.NoError(t, err)
	require.ErrorIs(t, r.SettleRunpayBill(ctx, l.UserID, bill.ID, admin, bill.UsageCount), service.ErrLineBillChanged)
	l, err = r.Get(ctx, l.ID)
	require.NoError(t, err)
	require.Zero(t, l.BillingPeriodUsed)
	require.EqualValues(t, 5, l.RecordCount)
	require.Equal(t, "0.16", l.RecordAmount.String())
	stale := preview(upload(row(0, "A", "a4")))
	updated := decimal.RequireFromString("0.04")
	l.ModelPrices[0].Sale = &updated
	require.NoError(t, r.Save(ctx, l))
	_, err = s.ImportUsage(ctx, stale)
	require.ErrorIs(t, err, service.ErrLineChanged)
	l, err = r.Get(ctx, l.ID)
	require.NoError(t, err)
	_, err = s.ImportUsage(ctx, preview(upload(row(0, "A", "a4"))))
	require.NoError(t, err)
	page, err = r.ListRunpayBills(ctx, l.UserID, 1, 20)
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.Equal(t, "0.2", page.Items[0].Amount.String())
	require.Len(t, page.Items[0].ModelItems, 3)
	require.EqualValues(t, 3, page.Items[0].ModelItems[0].Count)
	require.EqualValues(t, 6, page.Items[0].UsageCount)
	// Settling between preview and publication must roll back all periods.
	more := preview(upload(row(0, "A", "a5"), row(-2, "B", "b4")))
	require.NoError(t, r.SettleRunpayBill(ctx, l.UserID, bill.ID, admin, 6))
	_, err = s.ImportUsage(ctx, more)
	require.ErrorIs(t, err, service.ErrLineBillSettled)
	_, err = s.PreviewUsage(ctx, more)
	require.ErrorIs(t, err, service.ErrLineBillSettled)
	batches, err := r.UsageBatches(ctx, l.UserID)
	require.NoError(t, err)
	require.Len(t, batches, 3)
	page, err = r.ListRunpayBills(ctx, l.UserID, 1, 20)
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.Equal(t, "paid", page.Items[0].Status)
	require.Equal(t, "0.2", page.Items[0].Amount.String())
	require.NoError(t, r.Disable(ctx, l.UserID, l.ID, l.Revision))
	page, err = r.ListRunpayBills(ctx, l.UserID, 1, 20)
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
}

func TestDedicatedLineWeeklyRecordBillingAndMethodChange(t *testing.T) {
	s, repo, line, admin := usageFixture(t)
	ctx := context.Background()
	t.Cleanup(func() {
		_, err := integrationDB.Exec("DELETE FROM dedicated_line_bills WHERE user_id=$1", line.UserID)
		require.NoError(t, err)
	})
	save := func(method string) {
		t.Helper()
		line.SettlementMethod = method
		require.NoError(t, repo.Save(ctx, line))
		current, err := repo.Get(ctx, line.ID)
		require.NoError(t, err)
		line = current
	}
	line.BillingMode, line.SettlementCycle = "runpay", "weekly"
	cost, sale := decimal.NewFromInt(1), decimal.RequireFromString("1.23456789")
	line.ModelPrices = []service.LineModelPrice{{Model: "A", Cost: &cost, Sale: &sale}}
	save("quota")
	// Close an existing quota period at the switch, including the final delta.
	_, err := integrationDB.Exec("UPDATE dedicated_lines SET billing_period_start=NOW()-interval '2 hours' WHERE id=$1", line.ID)
	require.NoError(t, err)
	line.Quota.Used = 500000
	save("records")
	page, err := repo.ListRunpayBills(ctx, line.UserID, 1, 20)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "quota", page.Items[0].SettlementMethod)
	require.Equal(t, "2", page.Items[0].Amount.String())

	const header = "时间,类型,令牌,分组,模型,流,输入 Token,输出 Token,缓存读取,缓存写入,费用,耗时,IP,请求 ID,详情\n"
	row := func(at, id string) string {
		return at + ",消费,demo,g,A,否,10,20,0,0,999,1s,192.0.2.1," + id + ",ok\n"
	}
	preview := func(start, end, rows string) service.LineUsageUpload {
		t.Helper()
		in := service.LineUsageUpload{AdminID: admin, UserID: line.UserID, LineID: line.ID, Revision: line.Revision,
			Start: start, End: end, File: []byte(header + rows)}
		v, err := s.PreviewUsage(ctx, in)
		require.NoError(t, err)
		in.PreviewToken = v.PreviewToken
		return in
	}
	at := page.Items[0].PeriodStart.Add(time.Hour).In(time.FixedZone("Shanghai", 8*3600)).Format(time.DateTime)
	_, err = s.ImportUsage(ctx, preview(at, at, row(at, "overlap")))
	require.ErrorIs(t, err, service.ErrLineBillOverlap)

	const sunday, monday = "2024-12-29 23:59:59", "2024-12-30 00:00:00"
	first := preview(sunday, monday, row(sunday, "sun")+row(monday, "mon"))
	second := preview(monday, monday, row(monday, "mon-2"))
	// Distinct concurrent publications for one Key must keep both increments.
	results := make(chan error, 2)
	for _, in := range []service.LineUsageUpload{first, second} {
		go func(in service.LineUsageUpload) {
			_, err := s.ImportUsage(ctx, in)
			results <- err
		}(in)
	}
	err1, err2 := <-results, <-results
	require.NoError(t, err1)
	require.NoError(t, err2)
	batches, err := repo.UsageBatches(ctx, line.UserID)
	require.NoError(t, err)
	require.Len(t, batches, 2)
	page, err = repo.ListRunpayBills(ctx, line.UserID, 1, 20)
	require.NoError(t, err)
	require.Len(t, page.Items, 3)
	require.True(t, page.Items[2].PeriodEnd.Equal(page.Items[1].PeriodStart))
	require.Equal(t, "2.46913578", page.Items[1].Amount.String())
	require.EqualValues(t, 2, page.Items[1].UsageCount)
	require.Equal(t, "1.23456789", page.Items[2].Amount.String())
	save("quota")
	require.Zero(t, line.BillingPeriodUsed)
	require.EqualValues(t, 500000, line.Quota.Used)
}
