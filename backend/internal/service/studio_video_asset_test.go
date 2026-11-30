package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/imagefilestore"
	"github.com/stretchr/testify/require"
)

func TestStudioVideoAssetLocalLinks(t *testing.T) {
	local := imagefilestore.New(t.TempDir(), "test-secret", nil, nil)
	store := local.Storage(imagefilestore.Policy{
		BaseURL: "https://studio.example.com", MaxBytes: 1 << 20, Retention: time.Hour,
	})
	gateway := &OpenAIGatewayService{imageResponseUploader: NewImageResultUploader(store, "media/", 0, nil)}
	for _, test := range []struct {
		name, contentType string
		data              []byte
	}{
		{"image", "image/png", pngBytes},
		{"movie", "video/mp4", []byte("\x00\x00\x00\x18ftypisom\x00\x00\x00\x00")},
		{"audio", "audio/mp4", []byte("\x00\x00\x00\x18ftypM4A \x00\x00\x00\x00")},
	} {
		t.Run(test.name, func(t *testing.T) {
			link, err := gateway.StoreStudioVideoAsset(context.Background(), test.data, "application/octet-stream")
			require.NoError(t, err)
			require.Contains(t, link, "/v1/image-files/media/studio-video-assets/")

			response := httptest.NewRecorder()
			local.ServeHTTP(response, httptest.NewRequest(http.MethodGet, link, nil))
			require.Equal(t, http.StatusOK, response.Code)
			require.Equal(t, test.contentType, response.Header().Get("Content-Type"))
			require.Equal(t, test.data, response.Body.Bytes())

			response = httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, link, nil)
			req.URL.RawQuery = ""
			local.ServeHTTP(response, req)
			require.Equal(t, http.StatusNotFound, response.Code)
		})
	}
}

func TestStudioVideoAssetRejectsInvalidFiles(t *testing.T) {
	gateway := &OpenAIGatewayService{}
	for _, data := range [][]byte{nil, []byte("<svg onload='alert(1)'/>")} {
		_, err := gateway.StoreStudioVideoAsset(context.Background(), data, "image/png")
		require.ErrorContains(t, err, "素材格式不受支持")
	}
	_, err := gateway.StoreStudioVideoAsset(context.Background(), pngBytes, "image/png")
	require.ErrorContains(t, err, "视频素材存储未配置")
}

func TestStudioVideoAssetTypes(t *testing.T) {
	for _, test := range []struct {
		data, declared, want string
	}{
		{"\x00\x00\x00\x18ftypqt  \x00\x00\x00\x00", "application/octet-stream", "video/quicktime"},
		{"\x1a\x45\xdf\xa3\x9f\x42\x86\x81\x01", "application/octet-stream", "video/webm"},
		{"ID3\x03\x00\x00\x00\x00\x00\x00", "application/octet-stream", "audio/mpeg"},
		{"\xff\xfb\x90\x64", "audio/mpeg", "audio/mpeg"},
		{"RIFF\x24\x00\x00\x00WAVE", "audio/x-wav", "audio/wav"},
		{"\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00", "audio/mp4", "audio/mp4"},
	} {
		contentType, _ := studioVideoAssetType([]byte(test.data), test.declared)
		require.Equal(t, test.want, contentType)
	}
}
