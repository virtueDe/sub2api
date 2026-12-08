package service

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"
)

// VideoReferenceBilling is the tariff and measured input frozen at submission.
// A nil snapshot identifies requests using the original provider-specific tariff.
type VideoReferenceBilling struct {
	DurationMilliseconds int64               `json:"duration_ms"`
	PricePerSecond       float64             `json:"price_per_second"`
	ResolutionPending    bool                `json:"resolution_pending,omitempty"`
	RateMultiplier       float64             `json:"rate_multiplier"`
	TokenRateMultiplier  float64             `json:"token_rate_multiplier"`
	Model                string              `json:"model"`
	Pricing              ResolvedPricing     `json:"pricing"`
	GroupPricing         ChannelModelPricing `json:"group_pricing"`
	PricingAt            time.Time           `json:"pricing_at"`
	LongContextEnabled   bool                `json:"long_context_enabled"`
	verifiedURLs         []string
	LegacyGrokPrice      *VideoPriceConfig `json:"legacy_grok_price,omitempty"`
}

func (s *OpenAIGatewayService) VideoReferenceTariff(ctx context.Context, key *APIKey, publicModel, routingModel string, grok bool, resolution string) *VideoReferenceBilling {
	if key == nil || key.Group == nil || s.resolver == nil {
		return nil
	}
	model := firstNonEmpty(publicModel, routingModel)
	card := matchGroupModelPricing(key.Group, model)
	if card == nil && model != routingModel {
		model = routingModel
		card = matchGroupModelPricing(key.Group, model)
	}
	if card == nil || (card.ReferenceVideoPricePerSecond == nil && len(card.ReferenceVideoPricesPerSecond) == 0) {
		return nil
	}
	groupPricing := card.Clone()
	if groupPricing.BillingMode == "" || groupPricing.BillingMode == BillingModeToken {
		groupPricing.Intervals = nil
	}
	pricing := s.resolver.resolveConfiguredPricing(&groupPricing, model, PricingSourceGroup)
	var legacyGrokPrice *VideoPriceConfig
	if grok && pricing.Mode != BillingModeVideo && pricing.Mode != BillingModeToken {
		legacyKey := key
		if !apiKeyHasConfiguredVideoPrice(key, model, "480p") {
			legacyKey = s.apiKeyWithFreshGroupMediaPricing(ctx, key)
		}
		legacyGrokPrice = videoPriceConfigFromAPIKey(legacyKey)
	}
	tokenRate, _, videoRate := s.inflightEstimateDeps().rates(ctx, key)
	snapshot := &VideoReferenceBilling{
		PricePerSecond:      referenceVideoPrice(card, resolution),
		ResolutionPending:   strings.TrimSpace(resolution) == "" && len(card.ReferenceVideoPricesPerSecond) > 0,
		RateMultiplier:      math.Max(0, videoRate),
		TokenRateMultiplier: math.Max(0, tokenRate),
		Model:               model,
		Pricing:             *pricing,
		GroupPricing:        groupPricing,
		LegacyGrokPrice:     legacyGrokPrice,
		PricingAt:           time.Now(),
		LongContextEnabled:  key.Group.LongContextPricingEnabled,
	}
	if snapshot.ResolutionPending {
		// Account routing or upstream defaults can determine the final tier.
		// Reserve enough for each configured possibility before submitting.
		for _, price := range card.ReferenceVideoPricesPerSecond {
			if price != nil {
				snapshot.PricePerSecond = math.Max(snapshot.PricePerSecond, *price)
			}
		}
	}
	return snapshot
}

func referenceVideoPrice(card *ChannelModelPricing, resolution string) float64 {
	normalized, _ := lookupProviderVideoResolution(resolution)
	if price := card.ReferenceVideoPricesPerSecond[normalized]; price != nil {
		return *price
	}
	if card.ReferenceVideoPricePerSecond != nil {
		return *card.ReferenceVideoPricePerSecond
	}
	return 0
}

func (b *VideoReferenceBilling) ReferenceCost() (base, actual float64) {
	base = float64(b.DurationMilliseconds) / 1000 * b.PricePerSecond
	return base, base * b.RateMultiplier
}

func (b *VideoReferenceBilling) estimate(d inflightEstimateDeps, req InflightEstimateRequest) (float64, bool) {
	pricing := b.Pricing
	var base float64
	switch {
	case b.LegacyGrokPrice != nil:
		base = d.billing.CalculateVideoCost(b.Model, req.VideoResolution, max(1, req.Units), req.VideoDurationSeconds, b.LegacyGrokPrice, b.RateMultiplier).ActualCost
	case pricing.Mode == BillingModeVideo || pricing.Mode == BillingModePerRequest:
		price := maxPerRequestPrice(&pricing)
		if req.VideoResolution != "" {
			if tier, matched := lookupRequestTierPrice(&pricing, req.VideoResolution); matched {
				price = tier
			} else {
				price = pricing.DefaultPerRequestPrice
			}
		}
		units := float64(max(1, req.Units))
		if pricing.Mode == BillingModeVideo {
			if req.VideoDurationSeconds <= 0 {
				return 0, false
			}
			units *= float64(req.VideoDurationSeconds)
		}
		base = units * price * b.RateMultiplier
	case pricing.Mode == BillingModeToken:
		if pricing.BasePricing == nil {
			return 0, false
		}
		// Ark reports actual tokens when the task completes. Use the standard
		// inflight token ceilings when the create request has no token limit.
		in, out := tokenCounts(inflightReservationCfg(d.cfg), req.BodyBytes, req.MaxTokens)
		base = (float64(in)*pricing.BasePricing.InputPricePerToken + float64(out)*pricing.BasePricing.OutputPricePerToken) * b.TokenRateMultiplier
	default:
		return 0, false
	}
	_, reference := b.ReferenceCost()
	total := base + reference
	return total, total >= 0 && !math.IsNaN(total) && !math.IsInf(total, 0)
}

func (b *VideoReferenceBilling) ready(result *OpenAIForwardResult) bool {
	if b.LegacyGrokPrice != nil {
		return true
	}
	switch b.Pricing.Mode {
	case BillingModePerRequest:
		return true
	case BillingModeVideo:
		return result.VideoDurationSeconds > 0 && strings.TrimSpace(result.VideoResolution) != ""
	case BillingModeToken:
		return result.Usage.OutputTokens > 0
	default:
		return false
	}
}

func ApplyVideoReferenceBilling(result *OpenAIForwardResult, pending *GrokVideoPendingBilling) {
	if pending == nil || pending.ReferenceVideoBilling == nil {
		return
	}
	snapshot := pending.ReferenceVideoBilling
	if snapshot.ResolutionPending {
		resolved := *snapshot
		resolved.PricePerSecond = referenceVideoPrice(&resolved.GroupPricing, firstNonEmpty(pending.VideoResolution, result.VideoResolution))
		resolved.ResolutionPending = false
		result.ReferenceVideoBilling = &resolved
	} else {
		result.ReferenceVideoBilling = snapshot
	}
	if result.VideoOutputDurationSeconds > 0 {
		result.VideoDurationSeconds = result.VideoOutputDurationSeconds
	}
}

func (s *OpenAIGatewayService) calculateReferenceVideoTaskCost(ctx context.Context, result *OpenAIForwardResult, tokens UsageTokens, serviceTier string) (*CostBreakdown, error) {
	snapshot := result.ReferenceVideoBilling
	if !snapshot.ready(result) {
		return nil, errors.New("video task has no billable output usage")
	}
	pricing := snapshot.Pricing
	pricing.channelPricing = &snapshot.GroupPricing
	pricing.longContextPricingEnabled = snapshot.LongContextEnabled
	rate := snapshot.RateMultiplier
	units := float64(result.VideoCount)
	switch pricing.Mode {
	case BillingModeVideo:
		units *= float64(result.VideoDurationSeconds)
	case BillingModeToken:
		rate = snapshot.TokenRateMultiplier
	}
	var cost *CostBreakdown
	var err error
	if snapshot.LegacyGrokPrice != nil {
		cost = s.billingService.CalculateVideoCost(snapshot.Model, result.VideoResolution, result.VideoCount, result.VideoDurationSeconds, snapshot.LegacyGrokPrice, rate)
	} else {
		cost, err = s.billingService.CalculateCostUnified(CostInput{
			Ctx: ctx, Model: snapshot.Model, Tokens: tokens, RequestCount: result.VideoCount,
			UsageUnits: units, SizeTier: result.VideoResolution, RateMultiplier: rate,
			PricingAt: snapshot.PricingAt, ServiceTier: serviceTier,
			ReasoningEffort: optionalStringValue(result.ReasoningEffort),
			Resolver:        s.resolver, Resolved: &pricing,
		})
	}
	if err != nil {
		return nil, err
	}
	base, actual := snapshot.ReferenceCost()
	cost.TotalCost += base
	cost.ActualCost += actual
	cost.ReferenceVideoCost = actual
	return cost, nil
}
