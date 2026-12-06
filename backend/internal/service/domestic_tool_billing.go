package service

import (
	"fmt"
	"math"

	"github.com/Wei-Shaw/sub2api/internal/domain"
)

// DomesticToolUsage records calls, pages, seconds, or Unicode characters
// before conversion to the configured tariff unit.
type DomesticToolUsage struct {
	Tool     domain.DomesticTool `json:"tool"`
	Quantity float64             `json:"quantity"`
}

func (u DomesticToolUsage) tariffUnit() (string, float64) {
	switch u.Tool {
	case domain.DomesticToolSearch, domain.DomesticToolFetch:
		return "calls", 1000
	case domain.DomesticToolOCR:
		return "pages", 1000
	case domain.DomesticToolASR:
		return "seconds", 3600
	case domain.DomesticToolTTS:
		return "characters", 10000
	default:
		return "", 0
	}
}

// Unit reports the unit of Quantity as recorded in a usage log.
func (u DomesticToolUsage) Unit() string {
	unit, _ := u.tariffUnit()
	return unit
}

func calculateDomesticToolCost(usage DomesticToolUsage, apiKey *APIKey, rateMultiplier float64) (*CostBreakdown, error) {
	if apiKey == nil || apiKey.Group == nil || !domain.IsCNProviderPlatform(apiKey.Group.Platform) {
		return nil, fmt.Errorf("domestic tool %q requires a supported group", usage.Tool)
	}
	price := apiKey.Group.DomesticToolConfig[usage.Tool].Price
	if price == nil || *price < 0 || math.IsNaN(*price) || math.IsInf(*price, 0) {
		return nil, fmt.Errorf("domestic tool %q requires a configured price", usage.Tool)
	}
	_, divisor := usage.tariffUnit()
	if divisor == 0 || usage.Quantity < 0 || math.IsNaN(usage.Quantity) || math.IsInf(usage.Quantity, 0) ||
		(usage.Tool != domain.DomesticToolASR && usage.Quantity != math.Trunc(usage.Quantity)) {
		return nil, fmt.Errorf("invalid measured quantity for domestic tool %q", usage.Tool)
	}
	total := *price * (usage.Quantity / divisor)
	actual := total * math.Max(rateMultiplier, 0)
	if math.IsInf(total, 0) || math.IsNaN(actual) || math.IsInf(actual, 0) {
		return nil, fmt.Errorf("domestic tool %q produced an invalid cost", usage.Tool)
	}
	return &CostBreakdown{
		TotalCost:   total,
		ActualCost:  actual,
		BillingMode: string(BillingModePerRequest),
	}, nil
}
