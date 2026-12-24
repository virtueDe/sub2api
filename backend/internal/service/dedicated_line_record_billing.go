package service

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	apperrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

var (
	ErrLineBillSettled = apperrors.Conflict("LINE_BILL_SETTLED", "该账期已经结清，不能追加费用。本次未导入任何记录")
	ErrLineBillOverlap = apperrors.Conflict("LINE_BILL_OVERLAP", "部分记录与已有其他结算方式或周期的账单重叠，请核对后重新导入")
	ErrLineBillChanged = apperrors.Conflict("LINE_BILL_CHANGED", "账单金额已变化，请刷新后重新核对")
)

// The user projection intentionally has no cost or upstream usage fields.
type LineUserModelItem struct {
	Model  string          `json:"model"`
	Count  int64           `json:"count"`
	Sale   decimal.Decimal `json:"sale_price"`
	Amount decimal.Decimal `json:"amount"`
}

type LineModelItem struct {
	LineUserModelItem
	Cost decimal.Decimal `json:"cost_price"`
}

type LineRecordPeriod struct {
	Start  time.Time       `json:"period_start"`
	End    time.Time       `json:"period_end"`
	Count  int64           `json:"usage_count"`
	Amount decimal.Decimal `json:"amount"`
	Items  []LineModelItem `json:"model_items"`
}

func lineRecordStart(at time.Time, cycle string) time.Time {
	at = at.In(dedicatedLineBillingLocation)
	if cycle == DedicatedLineSettlementWeekly {
		at = at.AddDate(0, 0, -((int(at.Weekday()) + 6) % 7))
	}
	return time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, dedicatedLineBillingLocation)
}

// Every consumption request counts once, irrespective of its token counts or
// free-text details. The source fee column is never used for billing.
type usageCharges struct {
	cycle   string
	prices  map[string]LineModelPrice
	counts  map[time.Time]map[string]int64
	missing map[string]bool
}

func newUsageCharges(l *DedicatedLine) *usageCharges {
	c := &usageCharges{cycle: l.SettlementCycle, prices: make(map[string]LineModelPrice, len(l.ModelPrices)), counts: map[time.Time]map[string]int64{}, missing: map[string]bool{}}
	for _, p := range l.ModelPrices {
		if p.Cost != nil && p.Sale != nil && validLinePrice(*p.Sale) && validLinePrice(*p.Cost) {
			c.prices[p.Model] = p
		}
	}
	return c
}

func (c *usageCharges) add(r LineUsageRecord) error {
	if r.Type != "消耗" && r.Type != "消费" {
		return nil
	}
	price, ok := c.prices[r.Model]
	if !ok {
		// Keep only a bounded diagnostic, never a map of every unknown CSV value.
		if len(c.missing) < 10 {
			c.missing[strings.Clone(r.Model)] = true
		}
		return nil
	}
	at, err := time.ParseInLocation(time.DateTime, r.UsedAt, dedicatedLineBillingLocation)
	if err != nil {
		return invalidUsage("使用记录时间无效")
	}
	start := lineRecordStart(at, c.cycle)
	if c.counts[start] == nil {
		c.counts[start] = map[string]int64{}
	}
	c.counts[start][price.Model]++
	return nil
}

func (c *usageCharges) periods() ([]LineRecordPeriod, error) {
	missing, counts, prices := c.missing, c.counts, c.prices
	if len(missing) > 0 {
		names := make([]string, 0, len(missing))
		for id := range missing {
			names = append(names, id)
		}
		slices.Sort(names)
		return nil, invalidUsage("以下模型未定价，请先补齐成本和对客单价再导入（最多显示 10 个）：" + strings.Join(names, "、"))
	}
	periods := make([]LineRecordPeriod, 0, len(counts))
	for start, models := range counts {
		end, ok := NextDedicatedLineBillingBoundary(start, c.cycle)
		if !ok {
			return nil, errLineConfig
		}
		period := LineRecordPeriod{Start: start, End: end}
		for model, count := range models {
			p := prices[model]
			amount := p.Sale.Mul(decimal.NewFromInt(count))
			period.Count += count
			period.Amount = period.Amount.Add(amount)
			period.Items = append(period.Items, LineModelItem{Cost: *p.Cost, LineUserModelItem: LineUserModelItem{
				Model: model, Count: count, Sale: *p.Sale, Amount: amount,
			}})
		}
		if !period.Amount.LessThan(decimal.New(1, 12)) {
			return nil, invalidUsage("账期金额超出范围，请核对模型单价")
		}
		slices.SortFunc(period.Items, func(a, b LineModelItem) int { return strings.Compare(a.Model, b.Model) })
		periods = append(periods, period)
	}
	slices.SortFunc(periods, func(a, b LineRecordPeriod) int { return b.Start.Compare(a.Start) })
	return periods, nil
}

// Coalesce only equal price snapshots. A later adjustment never reprices
// requests already imported at an earlier rate.
func MergeLineModelItems(previous []byte, next []LineModelItem) ([]LineModelItem, error) {
	var items []LineModelItem
	if len(previous) > 0 {
		if err := json.Unmarshal(previous, &items); err != nil {
			return nil, err
		}
	}
	type itemKey struct{ model, cost, sale string }
	key := func(item LineModelItem) itemKey { return itemKey{item.Model, item.Cost.String(), item.Sale.String()} }
	indices := make(map[itemKey]int, len(items))
	for i, item := range items {
		indices[key(item)] = i
	}
	for _, item := range next {
		if i, ok := indices[key(item)]; ok {
			items[i].Count += item.Count
			items[i].Amount = items[i].Amount.Add(item.Amount)
		} else {
			items = append(items, item)
		}
	}
	return items, nil
}
