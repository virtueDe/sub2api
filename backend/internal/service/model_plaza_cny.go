package service

// Display-only mainland China list prices in CNY per million tokens (2026-12-06).
// Keep vendor quotes independent of credentials, channel prices and billing fallbacks.
// A missing model has no confirmed native price. A published free price is explicitly zero.
var plazaCNYCatalog = map[string]map[string]*PlazaOfficialPricing{
	PlatformZhipu: { // https://docs.bigmodel.cn/cn/guide/start/pricing
		"glm-5.4":                  cnyTokens(8, 28, 2),
		"glm-5.3":                  cnyTokens(8, 28, 2),
		"glm-5.2":                  cnyTokens(8, 28, 2),
		"glm-5.3-flash":            cnyTokens(0.8, 2.8, 0.23),
		"glm-5.3-flashx":           cnyTokens(2, 7, 0.57),
		"glm-5.3-flashx-legal":     cnyTokens(2, 7, 0.57),
		"glm-5.1":                  glm32KTiers(cnyTokens(6, 24, 1.3), cnyTokens(8, 28, 2)),
		"glm-5-turbo":              glm32KTiers(cnyTokens(5, 22, 1.2), cnyTokens(7, 26, 1.8)),
		"glm-5v-turbo":             glm32KTiers(cnyTokens(5, 22, 1.2), cnyTokens(7, 26, 1.8)),
		"glm-5":                    glm32KTiers(cnyTokens(4, 18, 1), cnyTokens(6, 22, 1.5)),
		"glm-4.7":                  glmOutputTiers(cnyTokens(2, 8, 0.4), cnyTokens(3, 14, 0.6), cnyTokens(4, 16, 0.8), 200000),
		"glm-4.5-air":              glmOutputTiers(cnyTokens(0.8, 2, 0.16), cnyTokens(0.8, 6, 0.16), cnyTokens(1.2, 8, 0.24), 128000),
		"glm-4.7-flashx":           cnyTokens(0.5, 3, 0.1),
		"glm-4.7-flash":            cnyTokens(0, 0, 0),
		"glm-4.5-flash":            cnyTokens(0, 0, 0), // Official alias for GLM-4.7-Flash.
		"glm-4.6v":                 glmVisionTiers(cnyTokens(1, 3, 0.2), cnyTokens(2, 6, 0.4), 128000),
		"glm-4.6v-flashx":          glmVisionTiers(cnyTokens(0.15, 1.5, 0.03), cnyTokens(0.3, 3, 0.03), 128000),
		"glm-4.6v-flash":           cnyTokens(0, 0, 0),
		"glm-4.5v":                 glmVisionTiers(cnyTokens(2, 6, 0.4), cnyTokens(4, 12, 0.8), 64000),
		"glm-4-plus":               cnyTokens(5, 5, 2.5),
		"glm-4-air-250414":         cnyTokens(0.5, 0.5, 0.25),
		"glm-4-airx":               cnyTokens(10, 10),
		"glm-4-long":               cnyTokens(1, 1, 0.5),
		"glm-z1-air":               cnyTokens(0.5, 0.5),
		"glm-z1-airx":              cnyTokens(5, 5),
		"glm-z1-flashx":            cnyTokens(0.1, 0.1),
		"glm-z1-flash":             cnyTokens(0, 0),
		"glm-4-flashx-250414":      cnyTokens(0.1, 0.1, 0.05),
		"glm-4-flash-250414":       cnyTokens(0, 0),
		"glm-4v-plus-0111":         cnyTokens(4, 4, 2),
		"glm-4v-flash":             cnyTokens(0, 0),
		"glm-4.1v-thinking-flashx": cnyTokens(2, 2),
		"glm-4.1v-thinking-flash":  cnyTokens(0, 0),
		"glm-image":                {Currency: "CNY", PerRequestPrice: float64Ptr(0.1)},
		"glm-4-voice":              {Currency: "CNY", TokenPrice: cnyPerToken(80)},
	},
	PlatformKimi: { // https://platform.kimi.com/docs/pricing/chat
		"kimi-k2.6":                cnyTokens(6.5, 27, 1.1),
		"kimi-k2.7-code":           cnyTokens(6.5, 27, 1.3),
		"kimi-k2.7-code-highspeed": cnyTokens(13, 54, 2.6),
		"kimi-k3":                  kimiCachePricing(20, 100, 2, 20, 40),
		"kimi-k3.1-pro":            kimiCachePricing(13, 68, 1.3, 13, 26),
		"kimi-k3.1-pro-highspeed":  kimiCachePricing(26, 136, 1.3, 26, 52),
	},
	PlatformMiniMax: { // https://platform.minimax.cn/docs/pricing/overview
		"minimax-m4":         cnyTokens(5, 20, 0.3),
		"minimax-m3.1-flash": cnyTokens(1, 4, 0.1),
		"minimax-m3": cnyTiers(
			cnyTier(0, 512000, "≤512K", cnyTokens(2.1, 8.4, 0.42)),
			cnyTier(512000, 0, ">512K", cnyTokens(4.2, 16.8, 0.84))),
	},
}

func cnyPerToken(perMillion float64) *float64 {
	return float64Ptr(perMillion / 1_000_000)
}

func cnyTokens(input, output float64, cacheRead ...float64) *PlazaOfficialPricing {
	quote := &PlazaOfficialPricing{Currency: "CNY", InputPrice: cnyPerToken(input), OutputPrice: cnyPerToken(output)}
	if len(cacheRead) > 0 {
		quote.CacheReadPrice = cnyPerToken(cacheRead[0])
	}
	return quote
}

func kimiCachePricing(input, output, read, write5m, write1h float64) *PlazaOfficialPricing {
	p := cnyTokens(input, output, read)
	p.CacheWritePrice = cnyPerToken(write5m)
	p.CacheWrite1hPrice = cnyPerToken(write1h)
	return p
}

func cnyTier(min, max int, label string, p *PlazaOfficialPricing) PricingInterval {
	iv := PricingInterval{MinTokens: min, TierLabel: label, InputPrice: p.InputPrice, OutputPrice: p.OutputPrice, CacheReadPrice: p.CacheReadPrice}
	if max > 0 {
		iv.MaxTokens = &max
	}
	return iv
}

func cnyTiers(first PricingInterval, rest ...PricingInterval) *PlazaOfficialPricing {
	return &PlazaOfficialPricing{Currency: "CNY", InputPrice: first.InputPrice, OutputPrice: first.OutputPrice, CacheReadPrice: first.CacheReadPrice, Intervals: append([]PricingInterval{first}, rest...)}
}

func glm32KTiers(short, long *PlazaOfficialPricing) *PlazaOfficialPricing {
	return cnyTiers(cnyTier(0, 31999, "<32K", short), cnyTier(31999, 0, "≥32K", long))
}

func glmVisionTiers(short, long *PlazaOfficialPricing, limit int) *PlazaOfficialPricing {
	return cnyTiers(cnyTier(0, 31999, "<32K", short), cnyTier(31999, limit-1, "≥32K", long))
}

// Both short-input tiers share the same input bounds. Their output condition is part of the vendor's quote.
func glmOutputTiers(shortOutput, longOutput, longInput *PlazaOfficialPricing, limit int) *PlazaOfficialPricing {
	return cnyTiers(cnyTier(0, 31999, "in <32K · out <200", shortOutput), cnyTier(0, 31999, "in <32K · out ≥200", longOutput), cnyTier(31999, limit-1, "in ≥32K", longInput))
}
