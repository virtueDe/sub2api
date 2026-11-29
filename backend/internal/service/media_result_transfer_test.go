package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/imagefilestore"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func mediaTransferTestService(t *testing.T, uploader *ImageResultUploader, enabled bool, ids ...int64) *OpenAIGatewayService {
	t.Helper()
	previous, _ := gatewayForwardingCache.Load().(*cachedGatewayForwardingSettings)
	t.Cleanup(func() { gatewayForwardingCache.Store(previousOrExpiredGatewaySettings(previous)) })
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{
		mediaResultTransferEnabled:              enabled,
		mediaResultTransferGroupIDs:             ids,
		imageUpstreamResponsePassthroughEnabled: true,
		expiresAt:                               time.Now().Add(time.Minute).UnixNano(),
	})
	return &OpenAIGatewayService{settingService: &SettingService{}, imageResponseUploader: uploader}
}

func previousOrExpiredGatewaySettings(previous *cachedGatewayForwardingSettings) *cachedGatewayForwardingSettings {
	if previous == nil {
		return &cachedGatewayForwardingSettings{}
	}
	return previous
}

func mediaTransferTestContext(group int64) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
	c.Set("api_key", &APIKey{ID: 11, GroupID: &group})
	return c, rec
}

func TestMediaResultTransferImageGroupPolicy(t *testing.T) {
	source := "https://upstream.test/image.png?signature=retained"
	data := base64.StdEncoding.EncodeToString(pngBytes)
	body := []byte(`{"data":[{"b64_json":"` + data + `"},{"url":"data:image/png;base64,` + data + `"},{"url":"` + source + `"},{"url":"` + data + `"}]}`)
	for _, tc := range []struct {
		name         string
		enabled      bool
		groups       []int64
		wantTransfer bool
	}{
		{"off", false, []int64{7}, false},
		{"empty", true, nil, false},
		{"different group", true, []int64{2}, false},
		{"selected group overrides passthrough", true, []int64{7}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storage := &fakeImageStorage{}
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, source, r.URL.String())
				require.Empty(t, r.Header.Get("Authorization"))
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/png"}}, Body: io.NopCloser(bytes.NewReader(pngBytes))}, nil
			})}
			s := mediaTransferTestService(t, NewImageResultUploader(storage, "images/", 0, client), tc.enabled, tc.groups...)
			c, rec := mediaTransferTestContext(7)
			s.WriteGeneratedImageResponse(c, http.StatusOK, "application/json", body)
			require.Equal(t, http.StatusOK, rec.Code)
			if !tc.wantTransfer {
				require.Empty(t, storage.saved)
				require.JSONEq(t, string(body), rec.Body.String())
				return
			}
			require.Len(t, storage.saved, 4)
			for _, item := range gjson.GetBytes(rec.Body.Bytes(), "data").Array() {
				require.True(t, strings.HasPrefix(item.Get("url").String(), "https://cdn.test/"))
				require.False(t, item.Get("b64_json").Exists())
			}
		})
	}
}

func TestMediaResultTransferAsyncOverridesItemAndAccountPassthrough(t *testing.T) {
	storage := &fakeImageStorage{}
	s := NewImageTaskServiceWithUploader(&imageTaskMemoryStore{}, NewImageResultUploader(storage, "images/", 0, nil), 0, 0)
	ctx := WithRequiredMediaResultTransfer(WithImageUpstreamResponsePassthroughItems(WithImageUpstreamResponsePassthrough(context.Background(), true), []bool{true}))
	owner := ImageTaskOwner{UserID: 1, APIKeyID: 2}
	task, err := s.Create(ctx, owner)
	require.NoError(t, err)
	data := base64.StdEncoding.EncodeToString(pngBytes)
	require.NoError(t, s.Complete(ctx, task.ID, http.StatusOK, json.RawMessage(`{"data":[{"b64_json":"`+data+`"}]}`)))
	task, err = s.Get(ctx, owner, task.ID)
	require.NoError(t, err)
	require.Len(t, storage.saved, 1)
	require.Contains(t, task.ImageURL, "https://cdn.test/")
	require.NotContains(t, string(task.Result), data)
}

func TestMediaResultTransferVideoKeepsProviderEnvelopeAndClientLink(t *testing.T) {
	storage := &fakeImageStorage{}
	mp4 := []byte("\x00\x00\x00\x18ftypisom\x00\x00\x00\x00")
	remote := "https://upstream.test/video.mp4?signature=retained"
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, remote, r.URL.String())
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(mp4))}, nil
	})}
	s := mediaTransferTestService(t, NewImageResultUploader(storage, "images/", 0, client), true, 7)
	key := VideoProviderTaskKey("kling_text_status", "task1")
	body := []byte(`{"data":{"task_status":"succeed","task_result":{"videos":[{"url":"` + remote + `","duration":"6"},{"video_base64":"` + base64.StdEncoding.EncodeToString(mp4) + `"}]}}}`)
	c, rec := mediaTransferTestContext(7)
	c.Set(VideoUnifiedContextKey, true)
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}}
	s.writeProviderVideoResponse(c, resp, body, &OpenAIForwardResult{ResponseID: key, VideoCount: 1}, "kling_text_status", &Account{ID: 8})
	require.Equal(t, 200, rec.Code)
	require.Len(t, storage.saved, 2)
	require.Equal(t, "video/mp4", storage.saved[0].contentType)
	require.Equal(t, mp4, storage.saved[1].data)
	require.Contains(t, gjson.Get(rec.Body.String(), "url").String(), "https://cdn.test/")
	require.Equal(t, "completed", gjson.Get(rec.Body.String(), "status").String())
	require.NotContains(t, rec.Body.String(), remote)
}

func TestMediaResultTransferStreamingAndStorageFailure(t *testing.T) {
	storage := &fakeImageStorage{}
	s := mediaTransferTestService(t, NewImageResultUploader(storage, "images/", 0, nil), true, 7)
	c, rec := mediaTransferTestContext(7)
	data := base64.StdEncoding.EncodeToString(pngBytes)
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(
		"event: image_generation.partial_image\ndata: {\"b64_json\":\"" + data + "\"}\n\n" +
			"event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"" + data + "\"}\n\n" +
			"data: [DONE]\n\n",
	))}
	_, n, _, _, err := s.handleOpenAIImagesStreamingResponse(resp, c, time.Now(), nil)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Len(t, storage.saved, 1)
	require.Contains(t, rec.Body.String(), "https://cdn.test/")
	require.NotContains(t, rec.Body.String(), data)
	require.NotContains(t, rec.Body.String(), "partial_image")
	require.True(t, strings.HasSuffix(rec.Body.String(), "data: [DONE]\n\n"))

	s.imageResponseUploader = nil
	c, rec = mediaTransferTestContext(7)
	s.WriteGeneratedImageResponse(c, 200, "application/json", []byte(`{"data":[{"url":"https://upstream.test/image.png"}]}`))
	require.Equal(t, 502, rec.Code)
	require.NotContains(t, rec.Body.String(), "upstream.test")
}

func TestMediaResultTransferWritesLocalVideoThatSupportsRangeRequests(t *testing.T) {
	ctx := context.Background()
	policy := imagefilestore.Policy{BaseURL: "https://local.test", MaxBytes: 1 << 20, Retention: time.Hour}
	local := imagefilestore.New(t.TempDir(), "test-secret", nil, nil)
	uploader := NewImageResultUploader(local.Storage(policy), "media/", 0, nil)
	s := &OpenAIGatewayService{}
	mp4 := []byte("\x00\x00\x00\x18ftypisom\x00\x00\x00\x00")
	link, err := s.saveGeneratedVideo(ctx, uploader, "task", func(context.Context) ([]byte, string, error) {
		return mp4, "application/octet-stream", nil
	})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, link, nil)
	req.Header.Set("Range", "bytes=4-7")
	rec := httptest.NewRecorder()
	local.ServeHTTP(rec, req)
	require.Equal(t, http.StatusPartialContent, rec.Code)
	require.Equal(t, "video/mp4", rec.Header().Get("Content-Type"))
	require.Equal(t, "ftyp", rec.Body.String())
}

func TestMediaResultTransferResponsesReusesCompletedImageLink(t *testing.T) {
	storage := &fakeImageStorage{}
	s := mediaTransferTestService(t, NewImageResultUploader(storage, "images/", 0, nil), true, 7)
	c, _ := mediaTransferTestContext(7)
	transfer := s.newResponsesImageTransfer(c)
	data := base64.StdEncoding.EncodeToString(pngBytes)
	item := `{"type":"image_generation_call","result":"` + data + `"}`
	done, err := transfer.rewrite([]byte(`{"type":"response.output_item.done","item":` + item + `}`))
	require.NoError(t, err)
	completed, err := transfer.rewrite([]byte(`{"type":"response.completed","response":{"output":[` + item + `]}}`))
	require.NoError(t, err)
	require.Len(t, storage.saved, 1)
	link := gjson.GetBytes(done, "item.result").String()
	require.Contains(t, link, "https://cdn.test/")
	require.Equal(t, link, gjson.GetBytes(completed, "response.output.0.result").String())
	require.NotContains(t, string(completed), data)
}

func TestMediaResultTransferNativeGeminiUsesFileData(t *testing.T) {
	storage := &fakeImageStorage{}
	s := mediaTransferTestService(t, NewImageResultUploader(storage, "images/", 0, nil), true, 7)
	c, _ := mediaTransferTestContext(7)
	s.EnableNativeGeminiImageTransfer(c)
	data := base64.StdEncoding.EncodeToString(pngBytes)
	body := []byte(`{"candidates":[{"content":{"parts":[{"text":"keep"},{"inlineData":{"mimeType":"image/png","data":"` + data + `"}}]}}]}`)
	out, err := transferNativeGeminiImages(c, body)
	require.NoError(t, err)
	require.Equal(t, "keep", gjson.GetBytes(out, "candidates.0.content.parts.0.text").String())
	part := gjson.GetBytes(out, "candidates.0.content.parts.1")
	require.False(t, part.Get("inlineData").Exists())
	require.Equal(t, "image/png", part.Get("fileData.mimeType").String())
	require.Contains(t, part.Get("fileData.fileUri").String(), "https://cdn.test/")
}
