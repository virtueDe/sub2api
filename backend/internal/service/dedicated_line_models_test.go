//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestDedicatedLineDiscoverModelsAndSavePrices(t *testing.T) {
	ctx := context.Background()
	repo := &lineTestRepo{}
	requests := 0
	body := `{"object":"list","data":[{"id":"models/z"},{"id":"alpha"},{"id":"alpha"}]}`
	s := DedicatedLineService{repo: repo, crypt: lineTestCrypt{}, client: &http.Client{Transport: lineTestTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		require.Equal(t, "Bearer demo-line-1234", req.Header.Get("Authorization"))
		require.Equal(t, "https", req.URL.Scheme)
		require.Equal(t, "line.example", req.URL.Host)
		require.Equal(t, http.MethodGet, req.Method)
		payload := body
		if req.URL.Path == "/api/usage/token/" {
			payload = sampleTokenQuota
		} else {
			require.Equal(t, "/v1/models", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(payload))}, nil
	})}}
	input := LineInput{LineSettings: LineSettings{Endpoint: "https://line.example/v1", Name: "A", Cost: decimal.NewFromInt(1), Sale: decimal.NewFromInt(2)}, Key: "demo-line-1234"}
	ids, err := s.LineModels(ctx, 42, input)
	require.NoError(t, err)
	require.Equal(t, []string{"alpha", "models/z"}, ids)
	cost, sale := decimal.RequireFromString("0.00127"), decimal.RequireFromString("0.003")
	input.ModelPrices = []LineModelPrice{{Model: "alpha", Cost: &cost, Sale: &sale}, {Model: "models/z"}}
	_, err = s.Configure(ctx, 42, input, true)
	require.NoError(t, err)
	for _, mode := range []string{DedicatedLineBillingQuota, DedicatedLineBillingRunpay} {
		repo.line.BillingMode = mode
		raw, err := json.Marshal(repo.line.userView())
		require.NoError(t, err)
		require.Contains(t, string(raw), `"model":"alpha","sale_price":"0.003"`)
		require.NotContains(t, string(raw), "cost_price")
		require.NotContains(t, string(raw), "0.00127")
		require.NotContains(t, string(raw), input.Key)
	}
	input.Key = ""
	input.LineID, input.Revision = repo.line.ID, repo.line.Revision
	_, err = s.LineModels(ctx, 42, input)
	require.NoError(t, err)
	body = `{"data":[]}`
	_, err = s.LineModels(ctx, 42, input)
	require.ErrorIs(t, err, errLineModels)
	_, err = s.LineModels(ctx, 43, input)
	require.ErrorIs(t, err, ErrLineUnavailable)
	input.Endpoint = "https://other.example"
	_, err = s.LineModels(ctx, 42, input)
	require.ErrorIs(t, err, errLineConfig)
	require.Equal(t, 4, requests)
}

func (l *DedicatedLine) priceUsage(rows []LineUsageRecord) ([]LineRecordPeriod, error) {
	c := newUsageCharges(l)
	for _, r := range rows {
		if err := c.add(r); err != nil {
			return nil, err
		}
	}
	return c.periods()
}

func TestDedicatedLineRecordPricePeriods(t *testing.T) {
	cost, sale, other := decimal.RequireFromString("0.00127"), decimal.RequireFromString("0.00300001"), decimal.RequireFromString("0.25")
	l := &DedicatedLine{Enabled: true, LineSettings: LineSettings{BillingMode: DedicatedLineBillingRunpay, SettlementMethod: LineMethodRecords, SettlementCycle: DedicatedLineSettlementDaily,
		ModelPrices: []LineModelPrice{{Model: "A", Cost: &cost, Sale: &sale}, {Model: "B", Cost: &cost, Sale: &other}, {Model: "C"}}}}
	rows := []LineUsageRecord{
		{UsedAt: "2026-12-20 23:59:59", Type: "消耗", Model: "A"},
		{UsedAt: "2026-12-20 00:00:00", Type: "消耗", Model: "A"},
		{UsedAt: "2026-12-20 01:00:00", Type: "消耗", Model: "B"},
		{UsedAt: "2026-12-21 00:00:00", Type: "消耗", Model: "B"},
		{UsedAt: "2026-12-22 18:00:00", Type: "消耗", Model: "B"},
		{UsedAt: "2026-12-22 18:01:00", Type: "充值", Model: "C"},
	}
	periods, err := l.priceUsage(rows)
	require.NoError(t, err)
	require.Len(t, periods, 3)
	require.Equal(t, "0.25600002", periods[2].Amount.String())
	require.EqualValues(t, 2, periods[2].Items[0].Count)
	require.Equal(t, "2026-12-20T00:00:00+08:00", periods[2].Start.Format(time.RFC3339))
	l.SettlementCycle = DedicatedLineSettlementWeekly
	periods, err = l.priceUsage(rows)
	require.NoError(t, err)
	require.Len(t, periods, 2)
	require.Equal(t, "0.5", periods[0].Amount.String())
	require.Equal(t, "2026-12-21T00:00:00+08:00", periods[0].Start.Format(time.RFC3339))
	require.True(t, periods[1].End.Equal(periods[0].Start))
	require.Equal(t, "2026-12-28T00:00:00+08:00", periods[0].End.Format(time.RFC3339))
	rows[5].Type = "消耗"
	_, err = l.priceUsage(rows)
	require.ErrorContains(t, err, "C")
	l.ModelPrices[2].Sale = &sale
	require.Error(t, l.validateModelPrices())
	l.ModelPrices[2] = l.ModelPrices[0]
	require.Error(t, l.validateModelPrices())
	s := DedicatedLineService{}
	require.NoError(t, s.refresh(context.Background(), l))
	bill := &DedicatedLineBill{ModelItems: periods[1].Items, Amount: periods[1].Amount}
	html, err := runpayBillMail(bill, true).render(map[string]string{})
	require.NoError(t, err)
	require.Contains(t, html, "0.00300001")
	require.Contains(t, html, "核对最新金额")
	require.NotContains(t, html, "0.00127")
	require.NotContains(t, html, "使用额度")
}
