//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVideoReferenceTariffSelectsPriceByModel(t *testing.T) {
	billing := &BillingService{}
	gateway := &OpenAIGatewayService{billingService: billing, resolver: NewModelPricingResolver(nil, billing)}
	groupID := int64(1)
	generationPrice, referencePrice, free := 0.10, 0.04, 0.0
	key := &APIKey{GroupID: &groupID, Group: &Group{RateMultiplier: 1, ModelPricing: []ChannelModelPricing{
		{Models: []string{"wan-*"}, BillingMode: BillingModeVideo, PerRequestPrice: &generationPrice, ReferenceVideoPricePerSecond: &referencePrice},
		{Models: []string{"wan-free"}, BillingMode: BillingModeVideo, PerRequestPrice: &generationPrice, ReferenceVideoPricePerSecond: &free},
		{Models: []string{"wan-legacy"}, BillingMode: BillingModeVideo, PerRequestPrice: &generationPrice},
	}}}
	ctx := context.Background()

	require.Nil(t, gateway.VideoReferenceTariff(ctx, key, "wan-legacy", "wan-legacy", false))
	require.Nil(t, gateway.VideoReferenceTariff(ctx, key, "unknown", "unknown", false))
	freeTariff := gateway.VideoReferenceTariff(ctx, key, "wan-free", "wan-free", false)
	require.NotNil(t, freeTariff)
	require.Zero(t, freeTariff.PricePerSecond)
	original := []byte(`{"reference_videos":["provider-asset-id"]}`)
	body, _, err := gateway.MeasureVideoReferences(ctx, freeTariff, original, "application/json", false, false)
	require.NoError(t, err)
	require.Equal(t, original, body)

	tariff := gateway.VideoReferenceTariff(ctx, key, "wan-paid", "wan-paid", false)
	require.NotNil(t, tariff)
	tariff.DurationMilliseconds = 3500
	result := &OpenAIForwardResult{}
	parseVideoProviderCompletion(PlatformWan, []byte(`{"output":{"task_status":"SUCCEEDED"},"usage":{"output_video_duration":5,"input_video_duration":3.5,"SR":"720P"}}`), result)
	require.Equal(t, 9, result.VideoDurationSeconds)
	ApplyVideoReferenceBilling(result, &GrokVideoPendingBilling{ReferenceVideoBilling: tariff})
	require.Equal(t, 5, result.VideoDurationSeconds)
	cost, err := gateway.calculateReferenceVideoTaskCost(ctx, result, UsageTokens{}, "")
	require.NoError(t, err)
	require.InDelta(t, 0.64, cost.ActualCost, 1e-12)
	require.InDelta(t, 0.14, cost.ReferenceVideoCost, 1e-12)
}

func TestVideoReferenceTariffUsesSeparateSeedanceMultipliers(t *testing.T) {
	billing := &BillingService{}
	gateway := &OpenAIGatewayService{billingService: billing, resolver: NewModelPricingResolver(nil, billing)}
	ctx := context.Background()
	groupID := int64(1)
	tokenPrice, referencePrice := 0.01, 0.04
	key := &APIKey{GroupID: &groupID, Group: &Group{RateMultiplier: 2, VideoRateIndependent: true, VideoRateMultiplier: 3, ModelPricing: []ChannelModelPricing{
		{Models: []string{"seedance-test"}, BillingMode: BillingModeToken, OutputPrice: &tokenPrice, ReferenceVideoPricePerSecond: &referencePrice},
	}}}
	tariff := gateway.VideoReferenceTariff(ctx, key, "seedance-test", "seedance-test", false)
	require.NotNil(t, tariff)
	tariff.DurationMilliseconds = 2500
	result := &OpenAIForwardResult{VideoCount: 1, Usage: OpenAIUsage{OutputTokens: 10}, ReferenceVideoBilling: tariff}
	cost, err := gateway.calculateReferenceVideoTaskCost(ctx, result, UsageTokens{OutputTokens: 10}, "")
	require.NoError(t, err)
	require.InDelta(t, 0.50, cost.ActualCost, 1e-12)
	require.InDelta(t, 0.30, cost.ReferenceVideoCost, 1e-12)
}

func TestVideoReferenceTariffPreservesGrokGenerationPrice(t *testing.T) {
	billing := &BillingService{}
	gateway := &OpenAIGatewayService{billingService: billing, resolver: NewModelPricingResolver(nil, billing)}
	ctx := context.Background()
	groupID := int64(1)
	generationPrice, referencePrice := 0.10, 0.04
	model := "grok-imagine-video"
	key := &APIKey{GroupID: &groupID, Group: &Group{RateMultiplier: 1, VideoPrice720P: &generationPrice, ModelPricing: []ChannelModelPricing{
		{Models: []string{model}, BillingMode: BillingModePerRequest, ReferenceVideoPricePerSecond: &referencePrice},
	}}}
	result := &OpenAIForwardResult{VideoCount: 1, VideoResolution: "720p", VideoDurationSeconds: 5}
	expected := gateway.calculateOpenAIVideoCost(ctx, model, key, result, 1)
	tariff := gateway.VideoReferenceTariff(ctx, key, model, model, true)
	require.NotNil(t, tariff)
	tariff.DurationMilliseconds = 3500
	result.ReferenceVideoBilling = tariff
	cost, err := gateway.calculateReferenceVideoTaskCost(ctx, result, UsageTokens{}, "")
	require.NoError(t, err)
	require.InDelta(t, expected.ActualCost+0.14, cost.ActualCost, 1e-12)
}
