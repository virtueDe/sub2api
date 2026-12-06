package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

var ErrDomesticToolUsageMissing = errors.New("upstream tool response did not include the usage required for billing")

// ForwardDomesticTool posts the original parameters to the selected account.
// The administrator's path is relative to that account's origin. In particular,
// a chat API base ending in a version or a protocol suffix cannot change it.
func (s *OpenAIGatewayService) ForwardDomesticTool(ctx context.Context, c *gin.Context, account *Account, tool domain.DomesticTool, setting domain.DomesticToolSetting, body []byte, requestQuantity float64) (*OpenAIForwardResult, string, error) {
	path := strings.TrimSpace(setting.Path)
	if path == "" {
		path = tool.DefaultPath()
	}
	if !domain.IsCNProviderPlatform(account.Platform) || !domain.ValidDomesticToolPath(path) {
		return nil, "", fmt.Errorf("invalid domestic tool account or path")
	}
	base, err := s.validateUpstreamBaseURL(account.GetOpenAIBaseURL())
	if err != nil {
		return nil, "", err
	}
	target, err := url.Parse(base)
	if err != nil {
		return nil, "", err
	}
	target.Path, target.RawPath, target.Fragment = path, "", ""
	target.RawQuery = c.Request.URL.RawQuery
	target.ForceQuery = c.Request.URL.ForceQuery
	token, _, err := s.getRequestCredential(ctx, c, account)
	if err != nil {
		return nil, "", err
	}
	upstreamCtx, cancel := detachUpstreamContext(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(upstreamCtx), http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	for _, name := range []string{"Content-Type", "Content-Encoding", "Accept", "Content-Language"} {
		for _, value := range c.Request.Header.Values(name) {
			req.Header.Add(name, value)
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	started := time.Now()
	resp, err := s.doOpenAIUpstream(req, proxyURL, account)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
	if err != nil {
		return nil, "", s.handleOpenAIUpstreamTransportError(ctx, c, account, err, true)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if s.rateLimitService != nil && resp.StatusCode >= http.StatusBadRequest {
			s.rateLimitService.HandleUpstreamError(ctx, account, resp.StatusCode, resp.Header, data)
		}
		writeGrokMediaResponse(c, resp, data, s.responseHeaderFilter)
		return nil, path, nil
	}
	if account.Platform == domain.PlatformMiniMax && domesticToolBodyReportsError(data) {
		writeGrokMediaResponse(c, resp, data, s.responseHeaderFilter)
		return nil, path, nil
	}

	quantity, measured := domesticToolBilledQuantity(tool, resp.Header, data, requestQuantity)
	if !measured && setting.Price != nil && *setting.Price > 0 {
		return nil, path, ErrDomesticToolUsageMissing
	}
	model := "tool-" + string(tool)
	result := &OpenAIForwardResult{
		RequestID:         "domestic-tool-" + uuid.NewString(),
		Model:             model,
		UpstreamModel:     model,
		UpstreamHeaders:   resp.Header,
		Duration:          time.Since(started),
		DomesticToolUsage: &DomesticToolUsage{Tool: tool, Quantity: quantity},
	}
	writeGrokMediaResponse(c, resp, data, s.responseHeaderFilter)
	return result, path, nil
}

func domesticToolBodyReportsError(body []byte) bool {
	// Some MiniMax APIs return HTTP 200 with the application error in base_resp.
	status := gjson.GetBytes(body, "base_resp.status_code")
	return status.Type == gjson.Number && status.Int() != 0
}
