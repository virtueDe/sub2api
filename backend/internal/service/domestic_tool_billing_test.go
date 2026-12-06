package service

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestDomesticToolBillingUnits(t *testing.T) {
	cases := []struct {
		tool     domain.DomesticTool
		quantity float64
		unit     string
		want     float64
	}{
		{domain.DomesticToolSearch, 1, "calls", 0.01},
		{domain.DomesticToolFetch, 3, "calls", 0.03},
		{domain.DomesticToolOCR, 25, "pages", 0.25},
		{domain.DomesticToolASR, 90.5, "seconds", 10 * 90.5 / 3600},
		{domain.DomesticToolTTS, 200, "characters", 0.20},
	}
	for _, tt := range cases {
		t.Run(string(tt.tool), func(t *testing.T) {
			price := 10.0
			groupID := int64(1)
			key := &APIKey{
				GroupID: &groupID,
				User:    &User{ID: 1},
				Group: &Group{Platform: domain.PlatformDeepseek, RateMultiplier: 1.5,
					DomesticToolConfig: domain.DomesticToolConfig{tt.tool: {Price: &price}}},
			}
			usage := &DomesticToolUsage{Tool: tt.tool, Quantity: tt.quantity}
			require.Equal(t, tt.unit, usage.Unit())

			ctx := context.Background()
			gateway := &OpenAIGatewayService{}
			cost, err := gateway.calculateOpenAIRecordUsageCost(ctx, &OpenAIForwardResult{DomesticToolUsage: usage},
				key, nil, 11, 12, 13, 1.5, UsageTokens{}, "", nil, false, time.Time{})
			require.NoError(t, err)
			require.InDelta(t, tt.want, cost.TotalCost, 1e-12)
			require.InDelta(t, tt.want*1.5, cost.ActualCost, 1e-12)
			require.Equal(t, string(BillingModePerRequest), cost.BillingMode)

			estimate, priced := gateway.EstimateInflightReservation(ctx, key, InflightEstimateRequest{DomesticToolUsage: usage})
			require.True(t, priced)
			require.Equal(t, cost.ActualCost, estimate)
		})
	}
}

func TestDomesticToolBillingRequiresExplicitPriceAndValidQuantity(t *testing.T) {
	key := &APIKey{User: &User{ID: 1}, Group: &Group{Platform: domain.PlatformDeepseek}}
	usage := DomesticToolUsage{Tool: domain.DomesticToolOCR, Quantity: 1}
	_, err := calculateDomesticToolCost(usage, key, 1)
	require.Error(t, err)

	zero := 0.0
	key.Group.DomesticToolConfig = domain.DomesticToolConfig{usage.Tool: {Price: &zero}}
	cost, err := calculateDomesticToolCost(usage, key, 1)
	require.NoError(t, err)
	require.Zero(t, cost.ActualCost)
	require.Equal(t, string(BillingModePerRequest), cost.BillingMode)

	for _, quantity := range []float64{-1, 1.5, math.NaN(), math.Inf(1)} {
		usage.Quantity = quantity
		_, err = calculateDomesticToolCost(usage, key, 1)
		require.Error(t, err)
	}
}

func TestDomesticToolRecordUsageChargesMeasuredDurationPerInvocation(t *testing.T) {
	logRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{}
	gateway := newOpenAIRecordUsageServiceForTest(logRepo, nil, nil, nil)
	gateway.usageBillingRepo = billingRepo
	groupID := int64(1)
	price := 36.0
	user := &User{ID: 2}
	key := &APIKey{
		ID: 3, GroupID: &groupID, User: user,
		Group: &Group{ID: groupID, Platform: domain.PlatformDeepseek, RateMultiplier: 1.2,
			DomesticToolConfig: domain.DomesticToolConfig{domain.DomesticToolASR: {Price: &price}}},
	}
	ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "same-client-id")
	estimate, priced := gateway.EstimateInflightReservation(ctx, key, InflightEstimateRequest{
		DomesticToolUsage: &DomesticToolUsage{Tool: domain.DomesticToolASR, Quantity: 1},
	})
	require.True(t, priced)
	require.InDelta(t, 0.012, estimate, 1e-12)

	usage := &DomesticToolUsage{Tool: domain.DomesticToolASR, Quantity: 75}
	for _, requestID := range []string{"domestic-tool-1", "domestic-tool-2"} {
		require.NoError(t, gateway.RecordUsage(ctx, &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{RequestID: requestID, Model: "tool-asr", DomesticToolUsage: usage},
			APIKey: key, User: user, Account: &Account{ID: 4, Platform: domain.PlatformDeepseek},
		}))
		require.Equal(t, requestID, billingRepo.lastCmd.RequestID)
		require.InDelta(t, 0.90, billingRepo.lastCmd.BalanceCost, 1e-12)
		require.Equal(t, requestID, logRepo.lastLog.RequestID)
		require.Equal(t, usage, logRepo.lastLog.DomesticToolUsage)
		require.InDelta(t, 1.2, logRepo.lastLog.RateMultiplier, 1e-12)
	}
	require.Equal(t, 2, billingRepo.calls)
}
