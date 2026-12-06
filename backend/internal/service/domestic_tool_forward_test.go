package service

import (
	"bytes"
	"encoding/binary"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type domesticToolTestUpstream func(*http.Request) (*http.Response, error)

func (f domesticToolTestUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return f(req)
}

func (f domesticToolTestUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return f(req)
}

func TestDomesticToolForwardKeepsOriginalParameters(t *testing.T) {
	gin.SetMode(gin.TestMode)
	price := 1.0
	for _, tc := range []struct {
		tool      domain.DomesticTool
		platform  string
		path      string
		expected  string
		mediaType string
		payload   string
		response  string
		header    http.Header
		quantity  float64
	}{
		{domain.DomesticToolSearch, PlatformKimi, "", "/v1/tools/searc", "application/json", "{ \"query\": \"中文\", \"limit\": 2 }", `{"results":[]}`, nil, 1},
		{domain.DomesticToolFetch, PlatformDeepseek, "/provider/web/fetch", "/provider/web/fetch", "application/json", `{"urls":["https://example.com"],"options":{"format":"text"}}`, `{"documents":[]}`, nil, 1},
		{domain.DomesticToolOCR, PlatformZhipu, "", "/v1/tools/ocr", "multipart/form-data; boundary=custom", "--custom\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.pdf\"\r\n\r\n%PDF\x00\r\n--custom--\r\n", `{"usage":{"pages":7}}`, nil, 7},
		{domain.DomesticToolASR, PlatformMiniMax, "", "/v1/tools/asr", "audio/mpeg", "\x00\x01\xff", `{"text":"transcribed","usage":{"duration_seconds":"12.5"}}`, nil, 12.5},
		{domain.DomesticToolTTS, PlatformMiniMax, "", "/v1/tools/tts", "application/json", `{"text":"你好，世界","speed":1.1}`, "\xff\x00\xf3", http.Header{"Content-Type": {"audio/mpeg"}, "X-Usage-Billable-Characters": {"6"}}, 6},
	} {
		t.Run(string(tc.tool), func(t *testing.T) {
			targetQuery := "x=a%20b&x=%2f&empty="
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/"+string(tc.tool)+"?"+targetQuery, strings.NewReader(tc.payload))
			c.Request.Header.Set("Content-Type", tc.mediaType)
			c.Request.Header.Set("Authorization", "Bearer gateway-key")

			account := &Account{ID: 1, Type: AccountTypeAPIKey, Platform: tc.platform,
				Credentials: map[string]any{"base_url": "https://upstream.example/chat/v4", "api_key": "provider-key"}}
			calls := 0
			service := &OpenAIGatewayService{httpUpstream: domesticToolTestUpstream(func(req *http.Request) (*http.Response, error) {
				calls++
				raw, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, "https://upstream.example"+tc.expected+"?"+targetQuery, req.URL.String())
				require.Equal(t, "Bearer provider-key", req.Header.Get("Authorization"))
				require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
				require.Equal(t, tc.mediaType, req.Header.Get("Content-Type"))
				require.Equal(t, tc.payload, string(raw))
				header := tc.header
				if header == nil {
					header = http.Header{"Content-Type": {"application/json"}}
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.response)), Header: header}, nil
			})}
			result, upstreamPath, err := service.ForwardDomesticTool(c.Request.Context(), c, account, tc.tool, domain.DomesticToolSetting{Path: tc.path, Price: &price}, []byte(tc.payload), 0)
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			require.Equal(t, tc.expected, upstreamPath)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, tc.response, rec.Body.String())
			require.NotEmpty(t, result.RequestID)
			require.Equal(t, &DomesticToolUsage{Tool: tc.tool, Quantity: tc.quantity}, result.DomesticToolUsage)
		})
	}
}

func TestDomesticToolPaidResponseNeedsReliableUsage(t *testing.T) {
	price := 1.0
	free := 0.0
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		price   *float64
		usage   *DomesticToolUsage
		missing bool
	}{
		{"missing", 200, `{"text":"ok"}`, &price, nil, true},
		{"free", 200, `{"text":"ok"}`, &free, &DomesticToolUsage{Tool: domain.DomesticToolASR}, false},
		{"reported_zero", 200, `{"usage":{"duration_seconds":0}}`, &price, &DomesticToolUsage{Tool: domain.DomesticToolASR}, false},
		{"reported_error", 200, `{"base_resp":{"status_code":1004},"usage":{"duration_seconds":60}}`, &price, nil, false},
		{"provider_error", 400, `{"error":"invalid format"}`, &price, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/asr", nil)
			service := &OpenAIGatewayService{httpUpstream: domesticToolTestUpstream(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			account := &Account{Type: AccountTypeAPIKey, Platform: PlatformMiniMax, Credentials: map[string]any{"api_key": "upstream"}}
			result, _, err := service.ForwardDomesticTool(c.Request.Context(), c, account, domain.DomesticToolASR, domain.DomesticToolSetting{Price: tc.price}, nil, 0)
			if tc.missing {
				require.ErrorIs(t, err, ErrDomesticToolUsageMissing)
				require.False(t, c.Writer.Written())
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.status, rec.Code)
			require.Equal(t, tc.body, rec.Body.String())
			if tc.usage == nil {
				require.Nil(t, result)
			} else {
				require.NotNil(t, result)
				require.Equal(t, tc.usage, result.DomesticToolUsage)
			}
		})
	}
}

func TestDomesticToolRequestMetersActualMedia(t *testing.T) {
	wav := []byte("RIFF\x00\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
	wav = append(wav, make([]byte, 24000)...)
	binary.LittleEndian.PutUint32(wav[4:], uint32(len(wav)-8))
	binary.LittleEndian.PutUint32(wav[40:], uint32(len(wav)-44))
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, err := writer.CreateFormFile("file", "recording.wav")
	require.NoError(t, err)
	_, err = part.Write(wav)
	require.NoError(t, err)
	require.NoError(t, writer.WriteField("duration_seconds", "0.01"))
	require.NoError(t, writer.Close())
	asrQuantity, _ := DomesticToolRequestUsage(domain.DomesticToolASR, writer.FormDataContentType(), form.Bytes(), nil)
	require.Equal(t, 1.5, asrQuantity)
	asrQuantity, _ = DomesticToolRequestUsage(domain.DomesticToolASR, "application/json", []byte(`{"duration_seconds":60}`), url.Values{"duration_seconds": {"12"}})
	require.Zero(t, asrQuantity)
	ttsQuantity, text := DomesticToolRequestUsage(domain.DomesticToolTTS, "application/json", []byte(`{"text":" 你好🙂 ","billable_characters":1}`), nil)
	require.Equal(t, 5.0, ttsQuantity)
	require.Equal(t, " 你好🙂 ", text)
	ttsQuantity, text = DomesticToolRequestUsage(domain.DomesticToolTTS, "application/json", []byte(`{"text":"短","text":"更多文字"}`), nil)
	require.Zero(t, ttsQuantity)
	require.Contains(t, text, "更多文字")

	form.Reset()
	writer = multipart.NewWriter(&form)
	part, err = writer.CreateFormFile("file", "page.jpg")
	require.NoError(t, err)
	_, err = part.Write([]byte{0xff, 0xd8, 0xff, 0xdb})
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	pages, _ := DomesticToolRequestUsage(domain.DomesticToolOCR, writer.FormDataContentType(), form.Bytes(), nil)
	require.Equal(t, 1.0, pages)
}
