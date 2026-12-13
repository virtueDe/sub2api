//go:build unit

package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGeminiAsyncImageModelAdmission(t *testing.T) {
	h := &AsyncImageHandler{openAI: &OpenAIGatewayHandler{gatewayService: &service.OpenAIGatewayService{}}}
	for _, model := range []string{"gemini-nano-banana-3", "models/gemini-nano-banana-3", "GEMINI-NANO-BANANA-3", "gemini-nano-banana-2.1", "gemini-3.1-flash-image-preview", "gemini-3-pro-image-preview"} {
		t.Run(model, func(t *testing.T) {
			body := `{"model":"` + model + `","prompt":"draw a cat"}`
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			require.NoError(t, h.validateRequest(c, service.PlatformGemini, []byte(body)))
			require.True(t, service.IsGeminiImageGenerationModel(model))
			require.True(t, service.IsGeminiImageGenerationIntent([]byte("{}"), model))
		})
	}
	for _, platform := range []string{service.PlatformGemini, service.PlatformComposite} {
		require.True(t, isImageModelForPlatform(platform, "gemini-nano-banana-3"), platform)
	}
	for _, model := range []string{"custom-gemini-nano-banana-3", "gemini-nano-banana-30", "gemini-nano-banana-3-preview", "gemini-nano-banana-3.1"} {
		require.False(t, service.IsGeminiImageGenerationModel(model), model)
	}
	ep := geminiImageGateEndpoints("gemini-nano-banana-3")[3]
	group := &service.Group{ID: 9400, Hydrated: true, Platform: service.PlatformGemini, Status: service.StatusActive, AllowImageGeneration: false}
	rec, _, scheduler := runGeminiImageGateEndpoint(t, ep, group, service.PlatformGemini)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), service.ImageGenerationPermissionMessage())
	require.Empty(t, scheduler.queriedGroupIDs())
}
