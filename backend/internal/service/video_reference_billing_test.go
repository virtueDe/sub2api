//go:build unit

package service

import (
	"context"
	"math"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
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

	require.Nil(t, gateway.VideoReferenceTariff(ctx, key, "wan-legacy", "wan-legacy", false, "720p"))
	require.Nil(t, gateway.VideoReferenceTariff(ctx, key, "unknown", "unknown", false, "720p"))
	freeTariff := gateway.VideoReferenceTariff(ctx, key, "wan-free", "wan-free", false, "720p")
	require.NotNil(t, freeTariff)
	require.Zero(t, freeTariff.PricePerSecond)
	original := []byte(`{"reference_videos":["provider-asset-id"]}`)
	body, _, err := gateway.MeasureVideoReferences(ctx, freeTariff, original, "application/json", false, false)
	require.NoError(t, err)
	require.Equal(t, original, body)

	tariff := gateway.VideoReferenceTariff(ctx, key, "wan-paid", "wan-paid", false, "720p")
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

func TestVideoReferenceTariffSelectsResolutionPriceAndFallsBackToBase(t *testing.T) {
	billing := &BillingService{}
	gateway := &OpenAIGatewayService{billingService: billing, resolver: NewModelPricingResolver(nil, billing)}
	groupID := int64(1)
	base, low, high := 0.50, 0.19, 0.55
	key := &APIKey{GroupID: &groupID, Group: &Group{ModelPricing: []ChannelModelPricing{{
		Models: []string{"happywan"}, BillingMode: BillingModeVideo,
		ReferenceVideoPricePerSecond:  &base,
		ReferenceVideoPricesPerSecond: map[string]*float64{"480p": &low, "1080p": &high},
	}}}}

	require.InDelta(t, low, gateway.VideoReferenceTariff(context.Background(), key, "happywan", "happywan", false, "480p").PricePerSecond, 1e-12)
	require.InDelta(t, high, gateway.VideoReferenceTariff(context.Background(), key, "happywan", "happywan", false, "1080P").PricePerSecond, 1e-12)
	require.InDelta(t, base, gateway.VideoReferenceTariff(context.Background(), key, "happywan", "happywan", false, "720p").PricePerSecond, 1e-12)
}

func TestVideoReferenceTariffResolutionZeroWaivesOnlyThatTier(t *testing.T) {
	billing := &BillingService{}
	gateway := &OpenAIGatewayService{billingService: billing, resolver: NewModelPricingResolver(nil, billing)}
	groupID := int64(1)
	base, free := 0.50, 0.0
	key := &APIKey{GroupID: &groupID, Group: &Group{ModelPricing: []ChannelModelPricing{{
		Models: []string{"happywan"}, BillingMode: BillingModeVideo,
		ReferenceVideoPricePerSecond:  &base,
		ReferenceVideoPricesPerSecond: map[string]*float64{"480p": &free},
	}}}}
	require.NotNil(t, gateway.VideoReferenceTariff(context.Background(), key, "happywan", "happywan", false, "480p"))
	require.Zero(t, gateway.VideoReferenceTariff(context.Background(), key, "happywan", "happywan", false, "480p").PricePerSecond)
	require.InDelta(t, base, gateway.VideoReferenceTariff(context.Background(), key, "happywan", "happywan", false, "720p").PricePerSecond, 1e-12)
}

func TestNormalizeGroupReferenceVideoPrices(t *testing.T) {
	zero, rate, negative, infinite := 0.0, 0.31, -0.01, math.Inf(1)
	p := ChannelModelPricing{Models: []string{"happywan"}, BillingMode: BillingModePerRequest, PerRequestPrice: &rate}
	p.ReferenceVideoPricesPerSecond = map[string]*float64{"HD": &rate, "480P": &zero}
	configured, err := normalizeGroupModelPricing(PlatformKling, []ChannelModelPricing{p})
	require.NoError(t, err)
	require.Equal(t, map[string]*float64{"720p": &rate, "480p": &zero}, configured[0].ReferenceVideoPricesPerSecond)
	require.Contains(t, p.ReferenceVideoPricesPerSecond, "HD")

	for _, tc := range []struct {
		name   string
		prices map[string]*float64
		reason string
	}{
		{"unknown", map[string]*float64{"1080i": &rate}, "INVALID_REFERENCE_VIDEO_RESOLUTION"},
		{"duplicate", map[string]*float64{"HD": &rate, "720p": &rate}, "INVALID_REFERENCE_VIDEO_RESOLUTION"},
		{"negative price", map[string]*float64{"720p": &negative}, "INVALID_REFERENCE_VIDEO_PRICE"},
		{"infinite price", map[string]*float64{"720p": &infinite}, "INVALID_REFERENCE_VIDEO_PRICE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p.ReferenceVideoPricesPerSecond = tc.prices
			_, err := normalizeGroupModelPricing(PlatformKling, []ChannelModelPricing{p})
			require.Error(t, err)
			require.Equal(t, tc.reason, infraerrors.FromError(err).Reason)
		})
	}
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
	tariff := gateway.VideoReferenceTariff(ctx, key, "seedance-test", "seedance-test", false, "")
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
	tariff := gateway.VideoReferenceTariff(ctx, key, model, model, true, "720p")
	require.NotNil(t, tariff)
	tariff.DurationMilliseconds = 3500
	result.ReferenceVideoBilling = tariff
	cost, err := gateway.calculateReferenceVideoTaskCost(ctx, result, UsageTokens{}, "")
	require.NoError(t, err)
	require.InDelta(t, expected.ActualCost+0.14, cost.ActualCost, 1e-12)
}
