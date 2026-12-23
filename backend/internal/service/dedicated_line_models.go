package service

import (
	"context"
	"io"
	"net/http"
	"strings"

	apperrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

const (
	LineMethodQuota   = "quota"
	LineMethodRecords = "records"
	maxLineModels     = 2000
)

var errLineModels = apperrors.ServiceUnavailable("LINE_MODELS_FAILED", "未能获取模型，请检查当前 Key 的 /v1/models 接口")

type LineModelPrice struct {
	Model string           `json:"model"`
	Cost  *decimal.Decimal `json:"cost_price,omitempty"`
	Sale  *decimal.Decimal `json:"sale_price,omitempty"`
}

type LineUserModelPrice struct {
	Model string           `json:"model"`
	Sale  *decimal.Decimal `json:"sale_price,omitempty"`
}

func (l *DedicatedLine) BillsFromRecords() bool {
	return l.BillingMode == DedicatedLineBillingRunpay && l.SettlementMethod == LineMethodRecords
}

func (l *DedicatedLine) userModelPrices() []LineUserModelPrice {
	prices := make([]LineUserModelPrice, 0, len(l.ModelPrices))
	for _, p := range l.ModelPrices {
		prices = append(prices, LineUserModelPrice{Model: p.Model, Sale: p.Sale})
	}
	return prices
}

func validLinePrice(p decimal.Decimal) bool {
	return p.IsPositive() && p.Exponent() >= -8 && p.Exponent() <= 11 && p.LessThan(decimal.New(1, 12))
}

func validLineModel(id string) bool {
	return id != "" && len(id) <= 255 && !strings.ContainsAny(id, "\r\n\x00") && !strings.HasPrefix(strings.ToLower(id), "sk-")
}

func (l *DedicatedLine) validateModelPrices() error {
	if len(l.ModelPrices) > maxLineModels {
		return apperrors.BadRequest("LINE_MODEL_LIMIT", "每条专线最多配置 2000 个模型")
	}
	seen := make(map[string]bool, len(l.ModelPrices))
	for i := range l.ModelPrices {
		p := &l.ModelPrices[i]
		p.Model = strings.TrimSpace(p.Model)
		if !validLineModel(p.Model) || seen[p.Model] {
			return apperrors.BadRequest("LINE_MODEL_INVALID", "模型名称无效或重复，请检查模型列表")
		}
		seen[p.Model] = true
		if p.Cost == nil && p.Sale == nil {
			continue
		}
		if p.Cost == nil || p.Sale == nil || !validLinePrice(*p.Cost) || !validLinePrice(*p.Sale) {
			return apperrors.BadRequest("LINE_MODEL_PRICE_INVALID", "请同时填写模型的成本和对客单价，均须为正数，最多 8 位小数")
		}
	}
	return nil
}

// Discover models only on the normalized origin used for quota checks. The
// existing client rejects redirects and disallowed addresses at dial time.
func (s *DedicatedLineService) LineModels(ctx context.Context, userID int64, in LineInput) ([]string, error) {
	l, err := s.prepareLine(ctx, userID, in)
	if err != nil {
		return nil, err
	}
	key, err := s.crypt.Decrypt(l.EncryptedKey)
	if err != nil {
		return nil, errLineModels
	}
	endpoint := strings.TrimSuffix(l.Endpoint, "/api/usage/token/") + "/v1/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errLineModels
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := s.client.Do(req)
	if err != nil {
		return nil, errLineModels
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, errLineModels
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, upstreamModelsBodyLimit+1))
	if err != nil || int64(len(body)) > upstreamModelsBodyLimit {
		return nil, errLineModels
	}
	// Preserve the exact ID that will later be used for matching CSV rows.
	ids, err := extractUpstreamModelIDsWithSelector(body, func(entry upstreamModelEntry) string { return entry.ID })
	if err != nil || len(ids) == 0 || len(ids) > maxLineModels {
		return nil, errLineModels
	}
	for _, id := range ids {
		if !validLineModel(id) || strings.Contains(id, key) {
			return nil, errLineModels
		}
	}
	return ids, nil
}
