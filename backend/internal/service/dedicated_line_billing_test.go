//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

type runpayOrderingRepo struct {
	DedicatedLineRepository
	events []string
}

func (r *runpayOrderingRepo) ClaimCheck(context.Context, *DedicatedLine) (bool, error) {
	return true, nil
}

func (r *runpayOrderingRepo) RecordRunpayBilling(context.Context, int64, int64, time.Time) (*DedicatedLineBill, error) {
	r.events = append(r.events, "bill")
	return nil, nil
}

func (r *runpayOrderingRepo) RecordCheck(context.Context, *DedicatedLine, *LineQuota) error {
	r.events = append(r.events, "check")
	return nil
}

func TestDedicatedLineRefreshClosesRunpayPeriodBeforeRecordingObservation(t *testing.T) {
	repo := &runpayOrderingRepo{}
	line := &DedicatedLine{ID: 1, Enabled: true, EncryptedKey: "encrypted:key",
		LineSettings: LineSettings{
			Name: "Runpay", Endpoint: "https://line.example/v1", Cost: decimal.NewFromInt(2), Sale: decimal.NewFromInt(3),
			BillingMode: DedicatedLineBillingRunpay, SettlementCycle: DedicatedLineSettlementDaily, Revision: 2,
		}}
	service := DedicatedLineService{repo: repo, crypt: lineTestCrypt{}, client: &http.Client{Transport: lineTestTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(sampleTokenQuota))}, nil
	})}}
	require.NoError(t, service.refresh(context.Background(), line))
	require.Equal(t, []string{"bill", "check"}, repo.events)
}

func TestNextDedicatedLineBillingBoundaryUsesShanghaiCalendar(t *testing.T) {
	loc := time.FixedZone("UTC", 0)
	start := time.Date(2026, time.December, 23, 15, 30, 0, 0, loc) // 23:30 Wednesday in Shanghai

	daily, ok := NextDedicatedLineBillingBoundary(start, DedicatedLineSettlementDaily)
	require.True(t, ok)
	require.Equal(t, time.Date(2026, time.December, 24, 0, 0, 0, 0, dedicatedLineBillingLocation), daily)

	weekly, ok := NextDedicatedLineBillingBoundary(start, DedicatedLineSettlementWeekly)
	require.True(t, ok)
	require.Equal(t, time.Date(2026, time.December, 28, 0, 0, 0, 0, dedicatedLineBillingLocation), weekly)
}

func TestNextDedicatedLineBillingBoundaryAtBoundaryStartsNextPeriod(t *testing.T) {
	start := time.Date(2026, time.December, 28, 0, 0, 0, 0, dedicatedLineBillingLocation)
	weekly, ok := NextDedicatedLineBillingBoundary(start, DedicatedLineSettlementWeekly)
	require.True(t, ok)
	require.Equal(t, time.Date(2027, time.January, 4, 0, 0, 0, 0, dedicatedLineBillingLocation), weekly)
}

func TestDedicatedLineRunpayReviewRequiredAfterMoreThanOneMissedBoundary(t *testing.T) {
	firstEnd := time.Date(2026, time.December, 28, 0, 0, 0, 0, dedicatedLineBillingLocation)
	require.False(t, DedicatedLineRunpayReviewRequired(firstEnd, DedicatedLineSettlementWeekly, firstEnd.Add(time.Minute)))
	require.True(t, DedicatedLineRunpayReviewRequired(firstEnd, DedicatedLineSettlementWeekly, firstEnd.AddDate(0, 0, 7)))
}

func TestDedicatedLineRunpayAmountUsesExistingQuotaConversion(t *testing.T) {
	amount := DedicatedLineRunpayAmount(500000, decimal.RequireFromString("2"), decimal.RequireFromString("3"))
	require.Equal(t, "1.5", amount.String())
	require.True(t, DedicatedLineRunpayAmount(0, decimal.NewFromInt(2), decimal.NewFromInt(3)).IsZero())
}

func TestDedicatedLineRunpayCardUsesOnlyCurrentPeriod(t *testing.T) {
	start := time.Date(2026, 12, 23, 15, 30, 0, 0, dedicatedLineBillingLocation)
	for _, cycle := range []string{DedicatedLineSettlementDaily, DedicatedLineSettlementWeekly} {
		t.Run(cycle, func(t *testing.T) {
			line := DedicatedLine{
				LineSettings: LineSettings{BillingMode: DedicatedLineBillingRunpay, SettlementCycle: cycle,
					Cost: decimal.NewFromInt(5), Sale: decimal.NewFromInt(9)},
				Enabled: true, CheckedAt: &start, BillingPeriodStart: &start,
				BillingCost: decimal.NewFromInt(2), BillingSale: decimal.NewFromInt(3),
				Quota: LineQuota{Used: 8000000, Unlimited: true},
			}
			// A previously used key starts at zero when first enabled.
			view := line.runpayUserView(start)
			require.Equal(t, "0", view.UsedAmount.String())
			require.Equal(t, "0", view.GeneratedCount.String())

			// Pending price edits must not change the open period or truncate a fractional quotient.
			line.BillingPeriodUsed = 3200000
			end, ok := NextDedicatedLineBillingBoundary(start, cycle)
			require.True(t, ok)
			view = line.runpayUserView(end.Add(-time.Second))
			require.Equal(t, "3", view.SalePrice.String())
			require.Equal(t, "9.6", view.UsedAmount.String())
			require.Equal(t, "3.2", view.GeneratedCount.String())

			view = line.runpayUserView(end)
			require.Nil(t, view.UsedAmount)
			require.Nil(t, view.GeneratedCount)
			require.Nil(t, view.CheckedAt)
			require.Equal(t, "9", view.SalePrice.String())

			line.CheckedAt, line.BillingPeriodStart = &end, &end
			line.BillingCost, line.BillingSale = line.Cost, line.Sale
			line.BillingPeriodUsed = 5000000
			view = line.runpayUserView(end)
			require.Equal(t, "18", view.UsedAmount.String())
			require.Equal(t, "2", view.GeneratedCount.String())
		})
	}
}

func TestRunpayBillEmailIncludesSettlementAndProtectsCustomerKeyTail(t *testing.T) {
	start := time.Date(2026, time.December, 21, 0, 0, 0, 0, dedicatedLineBillingLocation)
	bill := &DedicatedLineBill{
		ID: 12, UserID: 34, LineName: "Example", KeyTail: "secret", Cycle: DedicatedLineSettlementWeekly,
		PeriodStart: start, PeriodEnd: start.AddDate(0, 0, 7), UsedUnits: 1000000,
		CostPrice: decimal.NewFromInt(17), SalePrice: decimal.NewFromInt(29), Amount: decimal.RequireFromString("11.50"),
		GeneratedAt: start.AddDate(0, 0, 7), Status: "unpaid",
	}
	settings := map[string]string{SettingKeySiteName: "Example Site", SettingKeyFrontendURL: "https://example.test"}
	customerBody, err := runpayBillMail(bill, true).render(settings)
	require.NoError(t, err)
	require.Contains(t, customerBody, "$11.50")
	require.Contains(t, customerBody, "29.00")
	require.NotContains(t, customerBody, "17.00")
	require.Contains(t, customerBody, "2026-12-21 00:00")
	require.Contains(t, customerBody, "2026-12-27 23:59")
	require.NotContains(t, customerBody, "secret")

	adminBody, err := runpayBillMail(bill, false).render(settings)
	require.NoError(t, err)
	require.Contains(t, adminBody, "•••• secret")
	require.Contains(t, adminBody, "17.00 / 29.00")
}
