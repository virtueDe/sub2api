package service

import (
	"time"

	"github.com/shopspring/decimal"
)

const (
	DedicatedLineBillingQuota  = "quota"
	DedicatedLineBillingRunpay = "runpay"

	DedicatedLineSettlementDaily  = "daily"
	DedicatedLineSettlementWeekly = "weekly"
)

var dedicatedLineBillingLocation = time.FixedZone("Asia/Shanghai", 8*60*60)

type DedicatedLineBill struct {
	UsageCount       int64           `json:"usage_count"`
	SettlementMethod string          `json:"settlement_method"`
	ModelItems       []LineModelItem `json:"model_items,omitempty"`
	ID               int64           `json:"id"`
	LineID           int64           `json:"line_id"`
	UserID           int64           `json:"user_id,omitempty"`
	LineName         string          `json:"line_name"`
	KeyTail          string          `json:"key_tail"`
	Cycle            string          `json:"settlement_cycle"`
	PeriodStart      time.Time       `json:"period_start"`
	PeriodEnd        time.Time       `json:"period_end"`
	UsedUnits        int64           `json:"used_units"`
	CostPrice        decimal.Decimal `json:"cost_price"`
	SalePrice        decimal.Decimal `json:"sale_price"`
	Amount           decimal.Decimal `json:"amount"`
	Status           string          `json:"status"`
	ReviewRequired   bool            `json:"review_required"`
	GeneratedAt      time.Time       `json:"generated_at"`
	SettledAt        *time.Time      `json:"settled_at,omitempty"`
	SettledBy        *int64          `json:"settled_by,omitempty"`
}

type DedicatedLineBillPage struct {
	Items    []DedicatedLineBill `json:"items"`
	Total    int64               `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"page_size"`
}

// Customer bill responses deliberately exclude internal prices and operator details.
type UserRunpayBill struct {
	SettlementMethod string              `json:"settlement_method"`
	ModelItems       []LineUserModelItem `json:"model_items,omitempty"`
	ID               int64               `json:"id"`
	PeriodStart      time.Time           `json:"period_start"`
	PeriodEnd        time.Time           `json:"period_end"`
	Amount           decimal.Decimal     `json:"amount"`
	Status           string              `json:"status"`
	ReviewRequired   bool                `json:"review_required"`
}

type UserRunpayBillPage struct {
	Items    []UserRunpayBill `json:"items"`
	Total    int64            `json:"total"`
	Page     int              `json:"page"`
	PageSize int              `json:"page_size"`
}

type UserRunpayBillQuery struct {
	LineID       int64  `form:"line_id"`
	Revision     int64  `form:"revision"`
	AnchorBillID int64  `form:"anchor_bill_id"`
	Status       string `form:"status,default=unpaid"`
	Page         int    `form:"page,default=1"`
	PageSize     int    `form:"page_size,default=20"`
}

type DedicatedLineBillingSummary struct {
	UnpaidPeriods int64                     `json:"unpaid_periods"`
	HasRunpay     bool                      `json:"has_runpay"`
	ByLine        map[int64]RunpayLineCount `json:"by_line"`
	PreviousKeys  []RunpayKeyBills          `json:"previous_keys,omitempty"`
}

type RunpayLineCount struct {
	Revision      int64 `json:"revision"`
	UnpaidPeriods int64 `json:"unpaid_periods"`
}

type RunpayKeyBills struct {
	LineID        int64  `json:"line_id"`
	AnchorBillID  int64  `json:"anchor_bill_id"`
	KeyDigest     string `json:"-"`
	Name          string `json:"name"`
	KeyTail       string `json:"key_tail"`
	UnpaidPeriods int64  `json:"unpaid_periods"`
}

func validDedicatedLineBillingMode(mode string) bool {
	return mode == DedicatedLineBillingQuota || mode == DedicatedLineBillingRunpay
}

func validDedicatedLineSettlementCycle(cycle string) bool {
	return cycle == DedicatedLineSettlementDaily || cycle == DedicatedLineSettlementWeekly
}

// NextDedicatedLineBillingBoundary returns the next Shanghai midnight or Monday
// midnight after the period started. The interval is start-inclusive/end-exclusive.
func NextDedicatedLineBillingBoundary(start time.Time, cycle string) (time.Time, bool) {
	local := start.In(dedicatedLineBillingLocation)
	switch cycle {
	case DedicatedLineSettlementDaily:
		return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, dedicatedLineBillingLocation), true
	case DedicatedLineSettlementWeekly:
		days := (int(time.Monday) - int(local.Weekday()) + 7) % 7
		if days == 0 {
			days = 7
		}
		return time.Date(local.Year(), local.Month(), local.Day()+days, 0, 0, 0, 0, dedicatedLineBillingLocation), true
	default:
		return time.Time{}, false
	}
}

func DedicatedLineRunpayReviewRequired(periodEnd time.Time, cycle string, observedAt time.Time) bool {
	nextBoundary, ok := NextDedicatedLineBillingBoundary(periodEnd, cycle)
	return ok && !observedAt.Before(nextBoundary)
}

// DedicatedLineRunpayAmount applies the same period prices and precision to
// the user's running total and the bill generated when that period closes.
func DedicatedLineRunpayAmount(usedUnits int64, cost, sale decimal.Decimal) decimal.Decimal {
	if usedUnits <= 0 || !cost.IsPositive() || !sale.IsPositive() {
		return decimal.Zero
	}
	return decimal.NewFromInt(usedUnits).Mul(sale).DivRound(cost.Mul(decimal.NewFromInt(DedicatedLineUnitsPerDollar)), 8)
}

func (l *DedicatedLine) runpayUserView(now time.Time) *LineUserView {
	v := &LineUserView{
		ModelPrices: l.userModelPrices(), SettlementMethod: l.SettlementMethod,
		ID: l.ID, Name: l.Name, KeyTail: l.KeyTail, SalePrice: l.BillingSale, BillingMode: l.BillingMode,
		SettlementCycle: l.SettlementCycle, Revision: l.Revision, Failed: l.Failed,
	}
	if l.BillsFromRecords() {
		v.UsedAmount, v.UsageCount, v.CheckedAt = &l.RecordAmount, &l.RecordCount, l.RecordUpdatedAt
		return v
	}
	if l.BillingPeriodStart == nil {
		return v
	}
	end, ok := NextDedicatedLineBillingBoundary(*l.BillingPeriodStart, l.SettlementCycle)
	if !ok || !now.Before(end) {
		// During a delayed rollover, never label the previous period's usage as today's.
		v.SalePrice = l.Sale
		return v
	}
	if l.CheckedAt == nil || l.CheckedAt.Before(*l.BillingPeriodStart) || !l.BillingCost.IsPositive() || !l.BillingSale.IsPositive() {
		return v
	}
	v.CheckedAt = l.CheckedAt
	amount := DedicatedLineRunpayAmount(l.BillingPeriodUsed, l.BillingCost, l.BillingSale)
	count := amount.DivRound(l.BillingSale, 8)
	v.UsedAmount, v.GeneratedCount = &amount, &count
	return v
}
