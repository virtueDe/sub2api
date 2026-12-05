package service

import (
	"context"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// ForwardStoredVideoTaskContent serves a recorded storage result through the panel
// so its bytes can be added to a ZIP even when the storage origin has no CORS policy.
func (s *OpenAIGatewayService) ForwardStoredVideoTaskContent(c *gin.Context, task *VideoTask) (bool, error) {
	if !task.Detail.StoredResult || len(task.Detail.Results) == 0 {
		return false, nil
	}
	rawURL := task.Detail.Results[0]
	if uploader := s.mediaResultUploader(); uploader != nil {
		// A local store can be served directly, including installations with
		// a private hostname. The storage implementation validates the URL.
		if storage, ok := uploader.storage.(interface {
			OpenSignedContent(string) (*os.File, string, error)
		}); ok {
			file, contentType, err := storage.OpenSignedContent(rawURL)
			if err == nil {
				defer func() { _ = file.Close() }()
				if !validPanelVideoContentType(contentType) {
					return false, nil
				}
				c.Header("Content-Type", contentType)
				c.Header("X-Content-Type-Options", "nosniff")
				c.Header("Content-Disposition", "attachment")
				http.ServeContent(c.Writer, c.Request, "", time.Time{}, file)
				return true, nil
			}
		}
	}
	if err := validateMediaDownloadURL(rawURL); err != nil {
		return false, nil
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		return false, nil
	}
	resp, err := defaultImageDownloadHTTPClient().Do(req)
	if err != nil {
		return false, nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || !validPanelVideoContentType(resp.Header.Get("Content-Type")) {
		return false, nil
	}
	c.Header("X-Content-Type-Options", "nosniff")
	resp.Header.Set("Content-Disposition", "attachment")
	return true, writeGrokMediaContentResponse(c, resp)
}

func validPanelVideoContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && (strings.HasPrefix(mediaType, "video/") || mediaType == "application/octet-stream")
}

// Called only after the handler has selected the task's bound account. Status is
// fetched first so downloading without a prior poll still settles completed work.
func (s *OpenAIGatewayService) ForwardProviderVideoContent(ctx context.Context, c *gin.Context, a *Account, endpoint GrokMediaEndpoint, key string) (*OpenAIForwardResult, error) {
	statusContext, _ := gin.CreateTestContext(httptest.NewRecorder())
	statusContext.Request = c.Request.Clone(ctx)
	statusContext.Set(VideoCaptureResponseContextKey, true)
	statusContext.Set("api_key", getAPIKeyFromContext(c))
	var result *OpenAIForwardResult
	var err error
	if endpoint.IsVideoAPIPassthrough() {
		result, err = s.forwardVideoAPIPassthrough(ctx, statusContext, a, endpoint, key, nil, "", false)
	} else if endpoint.IsSeedance() {
		result, err = s.ForwardSeedance(ctx, statusContext, a, endpoint, key, nil)
	} else {
		result, err = s.ForwardVideoProvider(ctx, statusContext, a, endpoint, key, nil, "")
	}
	if err != nil {
		return nil, err
	}
	value, ok := statusContext.Get(videoCapturedResponseKey)
	if !ok {
		return nil, fmt.Errorf("video status response is unavailable")
	}
	response, ok := value.(capturedVideoResponse)
	if !ok {
		return nil, fmt.Errorf("video status response is invalid")
	}
	if response.response.StatusCode >= 300 {
		writeGrokMediaResponse(c, response.response, response.body, s.responseHeaderFilter)
		return result, nil
	}
	if response.storedURL != "" {
		c.Header("Cache-Control", "private, no-store")
		c.Redirect(http.StatusTemporaryRedirect, response.storedURL)
		return result, nil
	}
	data := response.body
	provider := endpoint.VideoProvider()
	if endpoint.IsSeedance() {
		provider = PlatformSeedance
	}
	status := unifiedVideoResponse(endpoint, data, result)["status"]
	if status != "completed" {
		if status == "failed" {
			result.VideoFailed = true
		}
		c.JSON(http.StatusConflict, gin.H{"error": gin.H{"type": "video_not_ready", "message": "Video is not completed"}})
		return result, fmt.Errorf("video is not completed")
	}
	passthroughURL := ""
	if endpoint.IsVideoAPIPassthrough() {
		passthroughURL = videoAPIPassthroughContentURL(data, key)
	}
	if endpoint.IsVideoAPIPassthrough() && passthroughURL == "" {
		_, err := s.forwardVideoAPIPassthrough(ctx, c, a, endpoint, key, nil, "", true)
		return result, err
	}
	if provider == PlatformSora && !endpoint.IsVideoAPIPassthrough() {
		_, err := s.ForwardVideoProvider(ctx, c, a, "sora_content", key, nil, "")
		return result, err
	}
	path := ""
	switch provider {
	case PlatformSeedance:
		path = "content.video_url"
	case PlatformWan:
		path = "output.video_url"
	case PlatformKling:
		path = "data.task_result.videos.0.url"
	}
	rawURL := gjson.GetBytes(data, path).String()
	if endpoint.IsVideoAPIPassthrough() {
		rawURL = passthroughURL
	}
	if provider == PlatformWan && rawURL == "" {
		rawURL = gjson.GetBytes(data, "output.results.video_url").String()
	}
	target, err := url.Parse(rawURL)
	if err != nil || target.Scheme != "https" || target.Host == "" || target.User != nil {
		return nil, fmt.Errorf("invalid upstream video content URL")
	}
	// Public-media download transport checks DNS and connected addresses, including
	// every redirect. No account credentials or header overrides enter this request.
	var proxy func(*http.Request) (*url.URL, error)
	if a.ProxyID != nil && a.Proxy != nil {
		proxyURL, err := url.Parse(a.Proxy.URL())
		if err != nil {
			return nil, err
		}
		proxy = http.ProxyURL(proxyURL)
	}
	client := newImageDownloadHTTPClient(proxy)
	client.Timeout = 5 * time.Minute
	defer client.CloseIdleConnections()
	method := http.MethodGet
	if c.Request.Method == http.MethodHead {
		method = http.MethodHead
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), nil)
	if err != nil {
		return nil, err
	}
	if value := strings.TrimSpace(c.GetHeader("Range")); value != "" {
		req.Header.Set("Range", value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 && resp.StatusCode != 206 && resp.StatusCode != 416 {
		return nil, fmt.Errorf("video content download status %d", resp.StatusCode)
	}
	return result, writeGrokMediaContentResponse(c, resp)
}
