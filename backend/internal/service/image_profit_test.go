package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func profitTestTime(hour int) time.Time {
	return time.Date(2026, 11, 8, hour, 0, 0, 0, ImageProfitLocation)
}
func profitTestPrice(id int64, scope string, scopeID int64, size, amount string, hour int) ImageProcurementPrice {
	return ImageProcurementPrice{ID: id, ScopeType: scope, ScopeID: scopeID, Model: "gemini-nano-banana-2.1", Resolution: size, UnitPrice: decimal.RequireFromString(amount), EffectiveAt: profitTestTime(hour)}
}
func profitTestUsage(hour int) ImageProfitUsage {
	return ImageProfitUsage{AccountID: 1, ChannelID: 2, Model: "gemini-nano-banana-2.1", Resolution: "1K", ImageCount: 2, Revenue: decimal.RequireFromString("0.8"), CreatedAt: profitTestTime(hour)}
}

func TestImageProfitPricesUseCallTimeAndAccountOverride(t *testing.T) {
	c := NewImageProfitCalculator([]ImageProcurementPrice{
		profitTestPrice(1, "channel", 2, "1K", "0.1", 0), profitTestPrice(2, "channel", 2, "1K", "0.2", 12),
		profitTestPrice(3, "account", 1, "1K", "0.3", 6), profitTestPrice(4, "account", 1, "1K", "0.25", 15),
	})
	for _, hour := range []int{1, 8, 13, 16} {
		c.Add(profitTestUsage(hour))
	}
	r := c.Report()
	require.Equal(t, "complete", r.Status)
	require.True(t, r.Revenue.Equal(decimal.RequireFromString("3.2")))
	require.True(t, r.KnownCost.Equal(decimal.RequireFromString("1.9")), r.KnownCost.String())
	require.True(t, r.Profit.Equal(decimal.RequireFromString("1.3")))
	require.Equal(t, 8, r.ImageCount)
	require.Equal(t, 4, r.RequestCount)
	require.Len(t, r.Lines[0].Costs, 3)
}

func TestImageProfitMixedSizesDoNotDuplicateRevenue(t *testing.T) {
	c := NewImageProfitCalculator([]ImageProcurementPrice{profitTestPrice(1, "account", 1, "1K", "0.1", 0), profitTestPrice(2, "account", 1, "4K", "0.3", 0)})
	u := profitTestUsage(10)
	u.Resolution = "4K"
	u.Breakdown = map[string]int{"1K": 1, "4K": 1, "image_cache_read_tokens": 99}
	c.Add(u)
	r := c.Report()
	require.Equal(t, 2, r.ImageCount)
	require.True(t, r.Revenue.Equal(decimal.RequireFromString("0.8")))
	require.True(t, r.KnownCost.Equal(decimal.RequireFromString("0.4")))
}

func TestImageProfitExcludesTokenBilledImagesButKeepsSourceProvenance(t *testing.T) {
	c := NewImageProfitCalculator([]ImageProcurementPrice{profitTestPrice(1, "account", 1, "1K", "0.1", 0)})
	tokenBilled := profitTestUsage(10)
	tokenBilled.ID = 41
	tokenBilled.BillingMode = string(BillingModeToken)
	tokenBilled.ImageCount = 5
	tokenBilled.Revenue = decimal.RequireFromString("2")
	c.Add(tokenBilled)

	perImage := profitTestUsage(10)
	perImage.ID = 42
	perImage.BillingMode = string(BillingModeImage)
	c.Add(perImage)

	report := c.Report()
	require.Equal(t, []int64{41, 42}, report.SourceIDs)
	require.Equal(t, 2, report.SourceCount)
	require.Equal(t, 1, report.RequestCount)
	require.Equal(t, 2, report.ImageCount)
	require.Equal(t, "0.8", report.Revenue.String())
	require.Equal(t, "0.2", report.KnownCost.String())
	require.Equal(t, "0.6", report.Profit.String())
}

func TestImageProfitMissingDataNeverBecomesZeroCost(t *testing.T) {
	for _, kind := range []string{"missing_price", "unknown_resolution", "inconsistent_image_count"} {
		t.Run(kind, func(t *testing.T) {
			u := profitTestUsage(10)
			switch kind {
			case "unknown_resolution":
				u.Resolution = ""
			case "inconsistent_image_count":
				u.Breakdown = map[string]int{"1K": 1}
			}
			c := NewImageProfitCalculator(nil)
			c.Add(u)
			r := c.Report()
			require.Equal(t, "incomplete", r.Status)
			require.Nil(t, r.Profit)
			require.Equal(t, 1, r.MissingCount)
			require.Nil(t, r.Lines[0].Profit)
			require.Nil(t, r.Lines[0].Costs[0].Cost)
			require.Equal(t, kind, r.Lines[0].Costs[0].MissingReason)
		})
	}
}

func TestImageProfitPaidMissingCountDefaultsToOne(t *testing.T) {
	prices := []ImageProcurementPrice{
		profitTestPrice(1, "account", 1, "1K", "0.04", 0),
		profitTestPrice(2, "account", 1, "2K", "0.04", 0),
		profitTestPrice(3, "account", 1, "4K", "0.04", 0),
	}
	for _, count := range []int{0, -1} {
		for _, resolution := range []string{"1K", ""} {
			t.Run(fmt.Sprintf("count_%d/resolution_%s", count, resolution), func(t *testing.T) {
				u := profitTestUsage(1)
				u.ID, u.ImageCount, u.Resolution = 42, count, resolution
				u.Breakdown = map[string]int{"image_cache_read_tokens": 99}
				original := u
				c := NewImageProfitCalculator(prices)
				c.Add(u)
				r := c.Report()
				require.Equal(t, "complete", r.Status)
				require.Equal(t, []int64{42}, r.SourceIDs)
				require.Equal(t, 1, r.SourceCount)
				require.Equal(t, 1, r.RequestCount)
				require.Equal(t, 1, r.ImageCount)
				require.Equal(t, 1, r.CountCorrections)
				require.Equal(t, "0.8", r.Revenue.String())
				require.Equal(t, "0.04", r.KnownCost.String())
				require.Equal(t, "0.76", r.Profit.String())
				if resolution == "" {
					require.Equal(t, "all_tiers", r.Lines[0].Costs[0].Resolution)
					require.Equal(t, []int64{1, 2, 3}, r.Lines[0].Costs[0].PriceIDs)
				}
				require.Equal(t, original, u, "profit accounting must not mutate source usage")
				require.Equal(t, map[string]int{"image_cache_read_tokens": 99}, u.Breakdown)
			})
		}
	}
}

func TestImageProfitDefaultCountStillRequiresValidPricesAndBreakdown(t *testing.T) {
	for _, scenario := range []struct{ name, reason string }{
		{"missing_price", "missing_price"},
		{"different_tier_prices", "unknown_resolution"},
		{"missing_tier", "unknown_resolution"},
		{"future_tier", "unknown_resolution"},
		{"inconsistent_breakdown", "inconsistent_image_count"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			prices := []ImageProcurementPrice{
				profitTestPrice(1, "account", 1, "1K", "0.04", 0),
				profitTestPrice(2, "account", 1, "2K", "0.04", 0),
				profitTestPrice(3, "account", 1, "4K", "0.04", 0),
			}
			u := profitTestUsage(1)
			u.ImageCount, u.Resolution = 0, ""
			switch scenario.name {
			case "missing_price":
				prices, u.Resolution = nil, "1K"
			case "different_tier_prices":
				prices[2].UnitPrice = decimal.RequireFromString("0.05")
			case "missing_tier":
				prices = prices[:2]
			case "future_tier":
				prices[2].EffectiveAt = profitTestTime(2)
			case "inconsistent_breakdown":
				u.Breakdown = map[string]int{"1K": 2}
			}
			c := NewImageProfitCalculator(prices)
			c.Add(u)
			r := c.Report()
			require.Equal(t, "incomplete", r.Status)
			require.Equal(t, 1, r.ImageCount)
			require.Equal(t, 1, r.CountCorrections)
			require.Equal(t, 1, r.MissingCount)
			require.True(t, r.KnownCost.IsZero())
			require.Nil(t, r.Profit)
			require.Equal(t, scenario.reason, r.Lines[0].Costs[0].MissingReason)
		})
	}
}

func TestImageProfitMissingCountRequiresPositiveRevenueToDefault(t *testing.T) {
	for _, scenario := range []struct {
		name, revenue, reason string
		confirmedLoss         bool
	}{
		{"zero_charge", "0", "unconfirmed_charge", false},
		{"negative_charge", "-0.1", "unconfirmed_charge", false},
		{"confirmed_loss", "0", "unknown_image_count", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			u := profitTestUsage(1)
			u.ImageCount, u.Revenue, u.ConfirmedLoss = 0, decimal.RequireFromString(scenario.revenue), scenario.confirmedLoss
			c := NewImageProfitCalculator([]ImageProcurementPrice{profitTestPrice(1, "account", 1, "1K", "0.04", 0)})
			c.Add(u)
			r := c.Report()
			require.Zero(t, r.ImageCount)
			require.Zero(t, r.CountCorrections)
			require.True(t, r.KnownCost.IsZero())
			require.Nil(t, r.Profit)
			require.Equal(t, scenario.reason, r.Lines[0].Costs[0].MissingReason)
		})
	}
}

func TestImageProfitZeroPriceAndPerCallRounding(t *testing.T) {
	c := NewImageProfitCalculator([]ImageProcurementPrice{profitTestPrice(1, "account", 1, "1K", "0", 0)})
	u := profitTestUsage(1)
	u.Revenue = decimal.RequireFromString("0.000078125")
	c.Add(u)
	c.Add(u)
	r := c.Report()
	require.Equal(t, "complete", r.Status)
	require.True(t, r.Revenue.Equal(decimal.RequireFromString("0.00015626")))
	require.NotNil(t, r.Profit)
}

func TestImageProfitUnconfirmedZeroChargeCannotCreateProcurementLoss(t *testing.T) {
	c := NewImageProfitCalculator([]ImageProcurementPrice{profitTestPrice(1, "account", 1, "1K", "0.1", 0)})
	u := profitTestUsage(1)
	u.Revenue = decimal.Zero
	c.Add(u)
	r := c.Report()
	require.Equal(t, "incomplete", r.Status)
	require.Nil(t, r.Profit)
	require.True(t, r.KnownCost.IsZero())
	require.Equal(t, "unconfirmed_charge", r.Lines[0].Costs[0].MissingReason)
}

func TestImageProfitConfirmedLossIsPartOfCostNotAnExtraDeduction(t *testing.T) {
	c := NewImageProfitCalculator([]ImageProcurementPrice{profitTestPrice(1, "account", 1, "1K", "0.1", 0)})
	u := profitTestUsage(1)
	c.Add(u)
	u.Revenue, u.ConfirmedLoss = decimal.Zero, true
	c.Add(u)
	r := c.Report()
	require.Equal(t, "complete", r.Status)
	require.Equal(t, "0.8", r.Revenue.String())
	require.Equal(t, "0.4", r.KnownCost.String())
	require.Equal(t, "0.2", r.AbnormalLoss.String())
	require.Equal(t, "0.4", r.Profit.String())
	require.Equal(t, 1, r.LossRequests)
	require.Len(t, r.Lines[0].Costs, 2)
	require.NotEqual(t, r.Lines[0].Costs[0].AbnormalLoss, r.Lines[0].Costs[1].AbnormalLoss)
}

func TestImageProfitLossStillRequiresValidFacts(t *testing.T) {
	for _, kind := range []string{"missing_price", "unknown_image_count", "loss_confirmation_conflict"} {
		t.Run(kind, func(t *testing.T) {
			u := profitTestUsage(1)
			u.ConfirmedLoss, u.Revenue = true, decimal.Zero
			if kind == "unknown_image_count" {
				u.ImageCount = 0
			}
			if kind == "loss_confirmation_conflict" {
				u.Revenue = decimal.NewFromInt(1)
			}
			c := NewImageProfitCalculator(nil)
			c.Add(u)
			r := c.Report()
			require.Nil(t, r.Profit)
			require.True(t, r.AbnormalLoss.IsZero())
			require.Equal(t, kind, r.Lines[0].Costs[0].MissingReason)
		})
	}
}

func TestImageProfitConfirmedCountWithUnknownResolution(t *testing.T) {
	prices := []ImageProcurementPrice{
		profitTestPrice(1, "account", 1, "1K", "0.04", 0),
		profitTestPrice(2, "account", 1, "2K", "0.04", 0),
		profitTestPrice(3, "account", 1, "4K", "0.04", 0),
	}
	for _, scenario := range []string{"same_price", "different_price", "missing_price", "future_price", "unconfirmed_count", "inconsistent_breakdown"} {
		t.Run(scenario, func(t *testing.T) {
			p := append([]ImageProcurementPrice{}, prices...)
			u := profitTestUsage(1)
			u.CountCorrected, u.ImageCount, u.Resolution = true, 1, ""
			switch scenario {
			case "different_price":
				p[2].UnitPrice = decimal.RequireFromString("0.05")
			case "missing_price":
				p = p[:2]
			case "future_price":
				p[2].EffectiveAt = profitTestTime(2)
			case "unconfirmed_count":
				u.CountCorrected = false
			case "inconsistent_breakdown":
				u.Breakdown = map[string]int{"1K": 2}
			}
			c := NewImageProfitCalculator(p)
			c.Add(u)
			r := c.Report()
			if scenario != "same_price" {
				require.Nil(t, r.Profit)
				require.True(t, r.KnownCost.IsZero())
				return
			}
			require.Equal(t, "complete", r.Status)
			require.Equal(t, "0.04", r.KnownCost.String())
			require.Equal(t, 1, r.CountCorrections)
			require.Equal(t, "all_tiers", r.Lines[0].Costs[0].Resolution)
			require.Zero(t, r.Lines[0].Costs[0].PriceID)
			require.Equal(t, []int64{1, 2, 3}, r.Lines[0].Costs[0].PriceIDs)
		})
	}
}

func TestImageProfitExcludedAdminsKeepSourceProvenance(t *testing.T) {
	c := NewImageProfitCalculator(nil)
	u := profitTestUsage(1)
	u.ID, u.ExcludedAdmin, u.ImageCount = 42, true, 0
	c.Add(u)
	r := c.Report()
	require.Equal(t, []int64{42}, r.SourceIDs)
	require.Equal(t, 1, r.SourceCount)
	require.Equal(t, 1, r.ExcludedAdminRequests)
	require.Zero(t, r.RequestCount)
	require.Zero(t, r.ImageCount)
	require.Zero(t, r.MissingCount)
	require.Zero(t, r.CountCorrections)
	require.Empty(t, r.Lines)
	require.True(t, r.Revenue.IsZero())
	require.True(t, r.Profit.IsZero())
}

func TestImageProfitFutureAndCorrectedPriceVersions(t *testing.T) {
	c := NewImageProfitCalculator([]ImageProcurementPrice{profitTestPrice(1, "account", 1, "1K", "0.1", 10)})
	c.Add(profitTestUsage(9))
	require.Equal(t, "incomplete", c.Report().Status)
	prices := []ImageProcurementPrice{profitTestPrice(1, "account", 1, "1K", "0.1", 0), profitTestPrice(2, "account", 1, "1K", "0.2", 0)}
	c = NewImageProfitCalculator(prices)
	c.Add(profitTestUsage(1))
	require.True(t, c.Report().KnownCost.Equal(decimal.RequireFromString("0.4")))
}

func TestImageProfitDueDateUsesShanghaiSevenAM(t *testing.T) {
	require.Equal(t, "2026-11-06", ImageProfitDueDate(profitTestTime(6).UTC()).Format("2006-01-02"))
	require.Equal(t, "2026-11-07", ImageProfitDueDate(profitTestTime(7).UTC()).Format("2006-01-02"))
	require.Equal(t, "2026-11-07", ImageProfitDueDate(profitTestTime(23).UTC()).Format("2006-01-02"))
}

type imageProfitRepoStub struct {
	ImageProfitRepository
	pending []time.Time
	settled []time.Time
	price   *ImageProcurementPrice
}

func (s *imageProfitRepoStub) PendingDates(_ context.Context, _ time.Time, _ int) ([]time.Time, error) {
	return s.pending, nil
}
func (s *imageProfitRepoStub) Settle(_ context.Context, d time.Time, _ string, _ int64, _ bool) (*ImageProfitReport, error) {
	s.settled = append(s.settled, d)
	return &ImageProfitReport{}, nil
}
func (s *imageProfitRepoStub) CreatePrice(_ context.Context, p *ImageProcurementPrice) error {
	s.price = p
	return nil
}

func TestImageProfitCatchupAndPriceValidation(t *testing.T) {
	repo := &imageProfitRepoStub{pending: []time.Time{profitTestTime(0).AddDate(0, 0, -3), profitTestTime(0).AddDate(0, 0, -1)}}
	s := NewImageProfitService(repo, nil)
	require.NoError(t, s.RunDue(context.Background(), profitTestTime(8)))
	require.Equal(t, repo.pending, repo.settled)
	p := profitTestPrice(0, "account", 1, "1K", "0.123", 0)
	p.Note = "initial"
	p.CreatedBy = 1
	require.NoError(t, s.CreatePrice(context.Background(), &p))
	require.NotNil(t, repo.price)
	p.UnitPrice = decimal.RequireFromString("-0.1")
	require.Error(t, s.CreatePrice(context.Background(), &p))
	p.UnitPrice = decimal.RequireFromString("0.00000000001")
	require.Error(t, s.CreatePrice(context.Background(), &p))
	_, err := s.Recalculate(context.Background(), "2026-01-01", "", 1)
	require.Error(t, err)
	_, err = s.ListReports(context.Background(), "2026-01-02", "2026-01-01", false)
	require.Error(t, err)
}
