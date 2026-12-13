//go:build unit

package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const bananaEndpoint = "/v1/images/generations/async"
const bananaModel = "gemini-nano-banana-3"
const bananaPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII="
const bananaImage = `{"inlineData":{"mimeType":"image/png","data":"` + bananaPNG + `"}}`
const bananaPart = `{"text":"draw a cat"}`
const bananaContents = `[{"role":"user","parts":[` + bananaPart + `]}]`
const bananaOptions = `{"responseModalities":["TEXT","IMAGE"],"thinkingConfig":{"thinkingLevel":"MEDIUM","includeThoughts":false},"imageConfig":{"imageSize":"8K","aspectRatio":"1:1"}}`

type geminiAsyncTestUpstream struct {
	service.HTTPUpstream
	requests chan string
	response string
	status   int
}

func (u *geminiAsyncTestUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.requests <- req.Method + " " + req.URL.Path + " " + req.Header.Get("Content-Type") + "\n" + string(raw)
	return &http.Response{StatusCode: u.status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(u.response))}, nil
}

type geminiTestStore struct{ saves chan string }

func (s *geminiTestStore) Save(_ context.Context, key, mime string, b []byte) (string, error) {
	s.saves <- mime + " " + base64.StdEncoding.EncodeToString(b)
	return "https://cdn.example.test/" + key, nil
}

type geminiAsyncFixture struct {
	env      *cachedBillingEnv
	upstream *geminiAsyncTestUpstream
	uploader *geminiTestStore
	store    *asyncImageMemoryStore
	h        *AsyncImageHandler
	engine   *handlerPromptEngine
}

func newGeminiAsyncFixture(t *testing.T) *geminiAsyncFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	env := newCachedBillingEnv(t, 500, 900)
	env.group.AllowImageGeneration = true
	upstream := &geminiAsyncTestUpstream{requests: make(chan string, 16), status: 200}
	store := &asyncImageMemoryStore{tasks: map[string]*service.ImageTaskRecord{}}
	uploader := &geminiTestStore{saves: make(chan string, 24)}
	tasks := service.NewImageTaskServiceWithUploader(store, service.NewImageResultUploader(uploader, "images/", 0, nil), time.Hour, time.Minute)
	env.h.geminiCompatService = service.NewGeminiMessagesCompatService(&cachedBillingAccountRepo{accounts: env.accounts}, nil, nil, nil, nil, nil, upstream, nil, &config.Config{})
	env.h.openAIGatewayService = &service.OpenAIGatewayService{}
	engine := &handlerPromptEngine{mode: securityaudit.ModeBlocking, decision: &securityaudit.PromptDecision{Kind: securityaudit.DecisionAllow, AllowNextStage: true}}
	coordinator := securityaudit.NewCoordinator(nil, engine)
	env.h.securityAuditCoordinator = coordinator
	h := NewAsyncImageHandler(tasks, &OpenAIGatewayHandler{gatewayService: env.h.openAIGatewayService, securityAuditCoordinator: coordinator})
	h.SetGeminiHandler(env.h)
	f := &geminiAsyncFixture{env, upstream, uploader, store, h, engine}
	f.reply(bananaImage)
	return f
}
func (f *geminiAsyncFixture) reply(parts string) {
	f.upstream.response = `{"candidates":[{"content":{"role":"model","parts":[` + parts + `]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["fruit"]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`
}

func (f *geminiAsyncFixture) submit(path, body string) *httptest.ResponseRecorder {
	return f.submitWithType(path, body, "application/json")
}

func (f *geminiAsyncFixture) submitWithType(path, body, mediaType string) *httptest.ResponseRecorder {
	return f.env.serve(http.MethodPost, path, body, nil, func(c *gin.Context) {
		c.Request.Header.Set("Content-Type", mediaType)
		f.h.Submit(c)
	})
}

func (f *geminiAsyncFixture) run(t *testing.T, path, body string) string {
	t.Helper()
	return f.awaitResult(t, f.submit(path, body))
}

func (f *geminiAsyncFixture) awaitResult(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	require.Equal(t, 202, rec.Code, rec.Body.String())
	id := gjson.GetBytes(rec.Body.Bytes(), "task_id").String()
	poll := gjson.GetBytes(rec.Body.Bytes(), "poll_url").String()
	require.NotEmpty(t, id)
	require.Equal(t, "/v1/images/tasks/"+id, poll)
	require.Equal(t, poll, rec.Header().Get("Location"))
	var result string
	require.Eventually(t, func() bool {
		response := f.env.serve(http.MethodGet, poll, "", gin.Params{{Key: "task_id", Value: id}}, f.h.Get)
		result = response.Body.String()
		return response.Code == 200 && gjson.Get(result, "status").String() != "processing"
	}, 5*time.Second, time.Millisecond*10)
	_, err := f.h.tasks.Get(context.Background(), service.ImageTaskOwner{UserID: f.env.apiKey.UserID, APIKeyID: f.env.apiKey.ID + 1}, id)
	require.ErrorIs(t, err, service.ErrImageTaskNotFound)
	evaluated, _, _ := f.engine.snapshot()
	require.Equal(t, 1, evaluated, "one pre-submit audit, even across multiple calls")
	return result
}

func (f *geminiAsyncFixture) assertWire(t *testing.T, model, expected string, n int) {
	t.Helper()
	require.Len(t, f.upstream.requests, n)
	for range n {
		prefix, raw, ok := strings.Cut(<-f.upstream.requests, "\n")
		require.True(t, ok)
		require.Equal(t, "POST /v1beta/models/"+model+":generateContent application/json", prefix)
		require.JSONEq(t, expected, raw)
	}
}

// Compare unbound history with the same request on the native endpoint.
// Only that endpoint owns the account-bound signature policy.
func nativeHistoryControl(t *testing.T, native string) string {
	t.Helper()
	f := newGeminiAsyncFixture(t)
	action := "/" + bananaModel + ":generateContent"
	rec := f.env.serve(http.MethodPost, "/v1beta/models"+action, native, gin.Params{{Key: "modelAction", Value: action}}, f.env.h.GeminiV1BetaModels)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, f.upstream.requests, 1)
	_, body, ok := strings.Cut(<-f.upstream.requests, "\n")
	require.True(t, ok)
	return body
}

func TestGeminiAsyncNativeWire(t *testing.T) {
	const expected = `{"contents":` + bananaContents + `,"generationConfig":` + bananaOptions + `}`
	const advanced = `"systemInstruction":{"parts":[{"text":"paint"}]},"tools":[{"googleSearch":{}}],"safetySettings":[],"toolConfig":{},"future":{"value":0,"enabled":false},"contents":[{"role":"user","parts":[{"text":"first"}]},{"role":"model","parts":[{"text":"model reply","thoughtSignature":"abc"}]},{"role":"user","parts":[{"fileData":{"mimeType":"video/mp4","fileUri":"https://example.test/a.mp4"}},{"text":"draw"}]}],"generationConfig":{"imageConfig":{"imageSize":"1536x768","imageOutputOptions":{"mimeType":"image/jpeg","compressionQuality":90}},"future":{"extra":[]}}}`
	for _, tc := range []struct {
		name, request, want string
		n                   int
	}{
		{"native", `{"model":"gemini-nano-banana-3","contents":` + bananaContents + `,"stream":false,"generationConfig":` + bananaOptions + `}`, expected, 1},
		{"prompt", `{"model":"gemini-nano-banana-3","prompt":"draw a cat","n":2,"generationConfig":` + bananaOptions + `}`, expected, 2},
		{"short", `{"model":"gemini-nano-banana-3","prompt":"draw a cat","size":"8k","aspect_ratio":"1:1"}`, `{"contents":` + bananaContents + `,"generationConfig":{"responseModalities":["IMAGE"],"imageConfig":{"aspectRatio":"1:1","imageSize":"8K"}}}`, 1},
		{"snake", `{"model":"models/gemini-nano-banana-3","contents":` + bananaContents + `,"generation_config":{"image_config":{"image_size":"8K"}}}`, `{"contents":` + bananaContents + `,"generationConfig":{"imageConfig":{"imageSize":"8K"}}}`, 1},
		{"history", `{"model":"gemini-nano-banana-3",` + advanced, `{` + advanced, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGeminiAsyncFixture(t)
			result := f.run(t, bananaEndpoint, tc.request)
			require.Equal(t, "completed", gjson.Get(result, "status").String(), result)
			want := tc.want
			if tc.name == "history" {
				_, _, audit := f.engine.snapshot()
				require.JSONEq(t, want, string(audit[0].Body), "prepared request must retain the original signature")
				want = nativeHistoryControl(t, want)
			}
			f.assertWire(t, bananaModel, want, tc.n)
			require.Len(t, f.uploader.saves, tc.n)
			require.NotContains(t, result, bananaPNG)
			require.Equal(t, "image/png", gjson.Get(result, "result.data.0.mime_type").String())
			require.Equal(t, "fruit", gjson.Get(result, "result.gemini.0.candidates.0.groundingMetadata.webSearchQueries.0").String())
			if tc.n > 1 {
				require.EqualValues(t, 1, gjson.Get(result, "result.gemini.1.candidates.0.content.parts.0.data_index").Int())
			}
		})
	}
}

func TestGeminiAsyncNativeRejectsBeforeCreate(t *testing.T) {
	f := newGeminiAsyncFixture(t)
	for i, input := range []string{
		`"prompt":"a","n":5`, `"prompt":"a","n":1.5`,
		`"prompt":"a","n":1,"n":2`,
		`"prompt":"a","image":"data:image/png;base64,!!!"`,
		`"prompt":"a","image":"https://127.0.0.1/image.png"`,
		`"prompt":"a","size":"1536x768","aspect_ratio":"1:1"`,
		`"contents":` + bananaContents + `,"n":5`,
		`"contents":[]`, `"contents":[{"parts":[]}]`, `"contents":[{"role":"model","parts":[{"text":"old"}]}]`,
		`"contents":` + bananaContents + `,"prompt":"other"`, `"stream":true,"contents":` + bananaContents,
		`"contents":` + bananaContents + `,"generationConfig":{"responseModalities":["TEXT"]}`,
		`"contents":` + bananaContents + `,"generationConfig":{"imageConfig":{"imageSize":"1536x768","aspectRatio":"1:1"}}`,
		`"contents":` + bananaContents + `,"generationConfig":{"imageConfig":{"background":"TRANSPARENT","imageOutputOptions":{"mimeType":"image/jpeg"}}}`,
		`"contents":` + bananaContents + `,"generationConfig":{"imageConfig":{"task":"SVG_LAYERING"}},"tools":[{"googleSearch":{}}]`,
		`"prompt":"draw","size":"4K","generationConfig":{"imageConfig":{"imageSize":"8K"}}`,
		`"prompt":"draw","generationConfig":{},"generation_config":{}`,
		`"contents":` + bananaContents + `,"outputConfig":{"outputUriPrefix":"https://example.test/"}`,
	} {
		rec := f.submit(bananaEndpoint, `{"model":"gemini-nano-banana-3",`+input+"}")
		require.Equalf(t, 400, rec.Code, "case %d: %s", i, rec.Body.String())
	}
	require.Empty(t, f.store.tasks)
	require.Empty(t, f.upstream.requests)
	n, _, _ := f.engine.snapshot()
	require.Zero(t, n)
}

func TestGeminiAsyncNativeAudit(t *testing.T) {
	f := newGeminiAsyncFixture(t)
	f.engine.decision = blockingHandlerPromptEngine().decision
	raw := `{"model":"gemini-nano-banana-3","contents":[{"role":"user","parts":[{"text":"first"}]},{"role":"model","parts":[{"text":"previous"}]},{"role":"user","parts":[{"text":"blocked"},` + bananaImage + `]}]}`
	rec := f.submit(bananaEndpoint, raw)
	require.Equal(t, 403, rec.Code, rec.Body.String())
	require.Empty(t, f.store.tasks)
	require.Empty(t, f.upstream.requests)
	n, _, requests := f.engine.snapshot()
	require.Equal(t, 1, n)
	require.Equal(t, service.ContentModerationProtocolGemini, string(requests[0].Protocol))
	input := service.ExtractContentModerationInput(service.ContentModerationProtocolGemini, requests[0].Body)
	require.Equal(t, "blocked", input.Text)
	require.Equal(t, []string{"data:image/png;base64," + bananaPNG}, input.Images)
}

func TestGeminiAsyncNativeArtifacts(t *testing.T) {
	f := newGeminiAsyncFixture(t)
	svg := base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><g id="layer"/></svg>`))
	f.reply(`{"thought":true,"inlineData":{"mimeType":"image/png","data":"aGk="}},{"text":"caption","thoughtSignature":"sig"},{"inlineData":{"mimeType":"image/svg+xml","data":"` + svg + `"}},` + bananaImage)
	result := f.run(t, bananaEndpoint, `{"model":"gemini-nano-banana-3","contents":`+bananaContents+`,"generationConfig":{"imageConfig":{"task":"SVG_LAYERING"}}}`)
	require.Equal(t, "completed", gjson.Get(result, "status").String(), result)
	require.Len(t, f.uploader.saves, 2)
	require.Equal(t, "image/svg+xml "+svg, <-f.uploader.saves)
	require.Equal(t, "image/png "+bananaPNG, <-f.uploader.saves)
	for i, ext := range []string{".svg", ".png"} {
		require.True(t, strings.HasSuffix(gjson.Get(result, fmt.Sprintf("result.data.%d.url", i)).String(), ext))
	}
	require.NotContains(t, result, svg)
	require.NotContains(t, result, bananaPNG)
	require.NotContains(t, result, "aGk=")
	require.Equal(t, "sig", gjson.Get(result, "result.gemini.0.candidates.0.content.parts.0.thoughtSignature").String())
}

func TestGeminiAsyncNativeCloud(t *testing.T) {
	for _, uri := range []string{"gs://example-bucket/out/a.png", "gs://other/out/a.png", "gs://example-bucket/outside/a.png", "gs://example-bucket/out/../a.png"} {
		t.Run(uri, func(t *testing.T) {
			f := newGeminiAsyncFixture(t)
			f.reply(`{"fileData":{"mimeType":"image/png","fileUri":"` + uri + `"}}`)
			result := f.run(t, bananaEndpoint, `{"model":"gemini-nano-banana-3","contents":`+bananaContents+`,"outputConfig":{"outputUriPrefix":"gs://example-bucket/out/"}}`)
			if uri == "gs://example-bucket/out/a.png" {
				require.Equal(t, "completed", gjson.Get(result, "status").String(), result)
				require.Equal(t, uri, gjson.Get(result, "result.data.0.file_uri").String())
				require.False(t, gjson.Get(result, "result.data.0.url").Exists())
			} else {
				require.Equal(t, "failed", gjson.Get(result, "status").String(), result)
			}
			require.Empty(t, f.uploader.saves)
		})
	}
}

func TestGeminiAsyncNativeUpstreamError(t *testing.T) {
	f := newGeminiAsyncFixture(t)
	f.upstream.status = http.StatusBadRequest
	f.upstream.response = `{"error":{"code":400,"message":"gemini-nano-banana-3 does not support 8K in this group","status":"INVALID_ARGUMENT"}}`
	result := f.run(t, bananaEndpoint, `{"model":"gemini-nano-banana-3","contents":`+bananaContents+`,"generationConfig":`+bananaOptions+`}`)
	require.Equal(t, "failed", gjson.Get(result, "status").String(), result)
	require.EqualValues(t, 400, gjson.Get(result, "http_status").Int(), result)
	require.Contains(t, result, "does not support 8K")
	require.Len(t, f.upstream.requests, 1)
	require.Empty(t, f.uploader.saves)
}

func TestGeminiAsyncImageModelsWire(t *testing.T) {
	const photo = `"data:image/png;base64,` + bananaPNG + `"`
	const content = `[{"role":"user","parts":[` + bananaPart + `,` + bananaImage + `,` + bananaImage + `]}]`
	for _, model := range []string{
		bananaModel, "gemini-nano-banana-2.1", "gemini-3.1-flash-image-preview",
		"gemini-3-pro-image-preview", "gemini-2.5-flash-image", "gemini-3.1-flash-lite-image",
	} {
		t.Run(model, func(t *testing.T) {
			const opts = `{"responseModalities":["TEXT","IMAGE"],"imageConfig":{"aspectRatio":"16:9","imageSize":"2K"},"thinkingConfig":{"includeThoughts":false}}`
			const expected = `{"contents":` + content + `,"generationConfig":` + opts + `}`
			for _, input := range []string{
				`"contents":` + content + `,"generationConfig":` + opts,
				`"prompt":"draw a cat","images":[{"image_url":` + photo + `},` + photo + `],"size":"2k","aspect_ratio":"16:9","generationConfig":{"responseModalities":["TEXT","IMAGE"],"thinkingConfig":{"includeThoughts":false}}`,
			} {
				f := newGeminiAsyncFixture(t)
				result := f.run(t, "/v1/images/edits/async", `{"model":"models/`+model+`",`+input+`}`)
				require.Equal(t, "completed", gjson.Get(result, "status").String(), result)
				f.assertWire(t, model, expected, 1)
			}
		})
	}
}

func TestGeminiAsyncCompatEdits(t *testing.T) {
	const ref = `"data:image/png;base64,` + bananaPNG + `"`
	for _, tc := range []struct{ name, input, parts, wantConfig string }{
		{"upscale", `"image":` + ref + `,"size":"8k","generationConfig":{"imageConfig":{"task":"UPSCALE"}}`, bananaImage, `{"imageSize":"8K","task":"UPSCALE"}`},
		{"size", `"image":` + ref + `,"prompt":"draw a cat","size":"1536x768","background":"opaque","output_format":"jpg","output_compression":87`, bananaPart + "," + bananaImage, `{"imageSize":"1536x768","background":"OPAQUE","imageOutputOptions":{"mimeType":"image/jpeg","compressionQuality":87}}`},
		{"mask", `"image":` + ref + `,"mask":` + ref + `,"prompt":"draw a cat","image_size":"1K"`, bananaPart + "," + strings.TrimSuffix(bananaImage, "}") + `,"imageMetadata":{"referenceType":"BASE_IMAGE"}},` + strings.TrimSuffix(bananaImage, "}") + `,"imageMetadata":{"referenceType":"MASK"}}`, `{"imageSize":"1K"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGeminiAsyncFixture(t)
			result := f.run(t, "/v1/images/edits/async", `{"model":"gemini-nano-banana-3",`+tc.input+`}`)
			require.Equal(t, "completed", gjson.Get(result, "status").String(), result)
			f.assertWire(t, bananaModel, `{"contents":[{"role":"user","parts":[`+tc.parts+`]}],"generationConfig":{"responseModalities":["IMAGE"],"imageConfig":`+tc.wantConfig+`}}`, 1)
		})
	}
}

func TestGeminiMultipartImageWire(t *testing.T) {
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	require.NoError(t, form.WriteField("prompt", "draw a cat"))
	require.NoError(t, form.WriteField("model", "gemini-3-pro-image-preview"))
	require.NoError(t, form.WriteField("generationConfig", `{"imageConfig":{"imageSize":"4K","aspectRatio":"3:2"}}`))
	raw, err := base64.StdEncoding.DecodeString(bananaPNG)
	require.NoError(t, err)
	part, err := form.CreateFormFile("image[]", "banana.png")
	require.NoError(t, err)
	_, err = part.Write(raw)
	require.NoError(t, err)
	require.NoError(t, form.Close())
	f := newGeminiAsyncFixture(t)
	rec := f.submitWithType("/v1/images/edits/async", buf.String(), form.FormDataContentType())
	result := f.awaitResult(t, rec)
	require.Equal(t, "completed", gjson.Get(result, "status").String(), result)
	f.assertWire(t, "gemini-3-pro-image-preview", `{"contents":[{"role":"user","parts":[`+bananaPart+`,`+bananaImage+`]}],"generationConfig":{"responseModalities":["IMAGE"],"imageConfig":{"imageSize":"4K","aspectRatio":"3:2"}}}`, 1)
}
