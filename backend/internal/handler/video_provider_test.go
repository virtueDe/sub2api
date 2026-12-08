//go:build unit

package handler

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type providerVideoUsageLogs struct {
	service.UsageLogRepository
	logs []*service.UsageLog
}

func (r *providerVideoUsageLogs) Create(_ context.Context, log *service.UsageLog) (bool, error) {
	r.logs = append(r.logs, log)
	return true, nil
}

func TestProviderVideoUnifiedLifecycleAndOwnership(t *testing.T) {
	for _, tc := range []struct{ platform, model, create, pending, path, failed, completed, referencePath string }{
		{service.PlatformSeedance, "seedance-public", `{"id":"job-1","status":"queued"}`, `{"id":"job-1","status":"running"}`, "/contents/generations/tasks", `{"id":"job-1","status":"failed"}`, `{"id":"job-1","status":"succeeded","content":{"video_url":"https://media.example.test/result.mp4"}}`, "content.0.video_url.url"},
		{service.PlatformWan, "wan2.6-t2v", `{"output":{"task_id":"job-1","task_status":"PENDING"}}`, `{"output":{"task_id":"job-1","task_status":"RUNNING"}}`, "/services/aigc/video-generation/video-synthesis", `{"output":{"task_id":"job-1","task_status":"FAILED"}}`, `{"output":{"task_id":"job-1","task_status":"SUCCEEDED","video_url":"https://media.example.test/result.mp4"}}`, "input.media.0.url"},
		{service.PlatformKling, "kling-v2-6", `{"code":0,"data":{"task_id":"job-1","task_status":"submitted"}}`, `{"code":0,"data":{"task_id":"job-1","task_status":"processing"}}`, "/videos/omni-video", `{"code":0,"data":{"task_id":"job-1","task_status":"failed"}}`, `{"code":0,"data":{"task_id":"job-1","task_status":"succeed","task_result":{"videos":[{"url":"https://media.example.test/result.mp4"}]}}}`, "video_list.0.video_url"},
		{service.PlatformSora, "sora-2", `{"id":"job-1","status":"queued"}`, `{"id":"job-1","status":"in_progress"}`, "/videos", `{"id":"job-1","status":"failed"}`, `{"id":"job-1","status":"completed"}`, "input_reference"},
	} {
		t.Run(tc.platform, func(t *testing.T) {
			h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false, tc.platform)
			logs := &providerVideoUsageLogs{}
			repo := grokMediaSlotRepo{openAIImagesFailoverAccountRepo: openAIImagesFailoverAccountRepo{accounts: []service.Account{{ID: 1, Platform: tc.platform, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 50, GroupIDs: []int64{24}, Credentials: map[string]any{"api_key": "test-key"}}}}}
			billing := &service.BillingService{}
			h.gatewayService = service.NewOpenAIGatewayService(repo, logs, nil, nil, nil, nil, bindings, h.cfg, nil, service.NewConcurrencyService(slots), billing, nil, nil, upstream,
				&service.DeferredService{}, nil, nil, service.NewModelPricingResolver(nil, billing), nil, nil, nil, nil)
			var owner int64
			statusBody := tc.pending
			settings := service.NewSettingService(imageDiagnosticHandlerSettings{userIDs: "[10]"}, h.cfg)
			upstream.call = func(req *http.Request, id int64) (*http.Response, error) {
				body := statusBody
				if strings.HasSuffix(req.URL.Path, "/content") {
					require.Equal(t, owner, id)
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"video/mp4"}}, Body: io.NopCloser(strings.NewReader("video"))}, nil
				}
				if req.Method == http.MethodPost {
					owner = id
					body = tc.create
					require.True(t, strings.HasSuffix(req.URL.Path, tc.path), req.URL.Path)
					payload, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					field := "model"
					if tc.platform == service.PlatformKling {
						field = "model_name"
					}
					require.Equal(t, tc.model, gjson.GetBytes(payload, field).String())
					require.Equal(t, testReferenceVideoDataURL(), gjson.GetBytes(payload, tc.referencePath).String())
				} else {
					require.Equal(t, owner, id)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			contextFor := func(method, id string) (*gin.Context, *httptest.ResponseRecorder) {
				c, w := grokMediaSlotContext(context.Background(), method == http.MethodPost)
				key, _ := middleware.GetAPIKeyFromContext(c)
				key.Group.Platform = tc.platform
				key.Group.RateMultiplier = 1
				price, referencePrice := 0.1, 0.04
				key.Group.ModelPricing = []service.ChannelModelPricing{{Platform: tc.platform, Models: []string{tc.model}, BillingMode: service.BillingModePerRequest, PerRequestPrice: &price, ReferenceVideoPricePerSecond: &referencePrice}}
				body := ""
				if method == http.MethodPost {
					reference := `"reference_videos":["` + testReferenceVideoDataURL() + `"]`
					if tc.platform == service.PlatformSora {
						reference = `"input_reference":"` + testReferenceVideoDataURL() + `"`
					}
					body = `{"model":"` + tc.model + `","prompt":"waves","seconds":20,"size":"1280x720",` + reference + `}`
				}
				c.Request = httptest.NewRequest(method, "/v1/videos", strings.NewReader(body))
				c.Request = c.Request.WithContext(service.WithImageDiagnosticSettings(c.Request.Context(), settings))
				c.Request.Header.Set("Content-Type", "application/json")
				c.Params = gin.Params{{Key: "request_id", Value: id}}
				return c, w
			}
			c, w := contextFor(http.MethodPost, "")
			h.ProviderVideos(c)
			require.Equal(t, 200, w.Code, w.Body.String())
			slots.assertReleased(t)
			id := gjson.Get(w.Body.String(), "id").String()
			require.True(t, strings.HasPrefix(id, "video_"))
			require.Equal(t, "queued", gjson.Get(w.Body.String(), "status").String())
			require.Len(t, bindings.pending, 1)
			statusEndpoint, taskKey, err := service.ParsePublicVideoTaskID(id)
			require.NoError(t, err)
			c, w = contextFor(http.MethodGet, id)
			h.ProviderVideos(c)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Equal(t, "in_progress", gjson.Get(w.Body.String(), "status").String())
			require.Equal(t, tc.model, gjson.Get(w.Body.String(), "model").String())
			slots.assertReleased(t)
			// GET has no model: composite pricing/quota context must be recovered
			// from the task provider, rather than another platform's same-name model.
			c, w = contextFor(http.MethodGet, id)
			compositeKey, _ := middleware.GetAPIKeyFromContext(c)
			compositeKey.Group.Platform = service.PlatformComposite
			h.ProviderVideos(c)
			require.Equal(t, 200, w.Code, w.Body.String())
			resolvedPlatform, ok := service.ResolvedTargetPlatformFromContext(c.Request.Context())
			require.True(t, ok)
			require.Equal(t, tc.platform, resolvedPlatform)
			for _, other := range []string{"user", "key", "group", "provider", "id"} {
				c, w = contextFor(http.MethodGet, id)
				key, _ := middleware.GetAPIKeyFromContext(c)
				switch other {
				case "user":
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 99, Concurrency: 5})
				case "key":
					key.ID = 99
				case "group":
					group := int64(99)
					key.GroupID = &group
				case "provider":
					key.Group.Platform = service.PlatformGrok
				case "id":
					c.Params = gin.Params{{Key: "request_id", Value: service.PublicVideoTaskID("wan:other")}}
				}
				before := upstream.calls
				h.ProviderVideos(c)
				require.Equal(t, 404, w.Code, other+": "+w.Body.String())
				require.Equal(t, before, upstream.calls)
				slots.assertReleased(t)
			}
			statusBody = tc.failed
			c, w = contextFor(http.MethodGet, id)
			h.ProviderVideos(c)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Equal(t, "failed", gjson.Get(w.Body.String(), "status").String())
			failure, ok := service.GetOpsStreamError(c)
			require.True(t, ok)
			require.Equal(t, "video_generation_failed", failure.Code)
			require.Equal(t, "waves", service.ImageGenerationDetailFromContext(c.Request.Context()).Prompt)
			require.Empty(t, bindings.billed)
			require.Empty(t, logs.logs)
			statusBody = tc.completed
			for range 2 {
				c, w = contextFor(http.MethodGet, id)
				h.ProviderVideos(c)
				require.Equal(t, 200, w.Code, w.Body.String())
				require.Equal(t, "completed", gjson.Get(w.Body.String(), "status").String())
			}
			// Native polling and Sora downloads must share the completed task's claim.
			c, w = contextFor(http.MethodGet, id)
			switch tc.platform {
			case service.PlatformSeedance:
				c.Params = gin.Params{{Key: "task_id", Value: "job-1"}}
				h.SeedanceTasks(c)
			case service.PlatformSora:
				c.Request = httptest.NewRequest(http.MethodGet, "/v1/videos/"+id+"/content", nil).WithContext(c.Request.Context())
				h.ProviderVideos(c)
			default:
				c.Params = gin.Params{{Key: "request_id", Value: "job-1"}}
				h.NativeVideoTasks(statusEndpoint)(c)
			}
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Len(t, logs.logs, 1)
			require.Len(t, bindings.billed, 1)
			require.Equal(t, service.StableGrokVideoBillingRequestID(taskKey), logs.logs[0].RequestID)
			require.InDelta(t, 0.17, logs.logs[0].ActualCost, 1e-12)
			require.NotNil(t, logs.logs[0].ReferenceVideoDurationMs)
			require.EqualValues(t, 1750, *logs.logs[0].ReferenceVideoDurationMs)
			require.Equal(t, string(service.BillingModePerRequest), *logs.logs[0].BillingMode)
			detail := logs.logs[0].ImageGeneration
			require.NotNil(t, detail)
			require.Equal(t, "waves", detail.Prompt)
			require.EqualValues(t, 20, detail.RequestParams["seconds"])
			require.NotEmpty(t, detail.Images)
			require.Equal(t, "video/mp4", detail.Images[0].MimeType)
			if tc.platform == service.PlatformSora {
				require.Equal(t, "/v1/videos/"+id+"/content", detail.Images[0].URL)
			} else {
				require.Equal(t, "https://media.example.test/result.mp4", detail.Images[0].URL)
			}
		})
	}
}

func TestProviderVideoPerRequestCompletionClaimsOnceWithoutUsage(t *testing.T) {
	for _, platform := range []string{service.PlatformSeedance, service.PlatformWan, service.PlatformKling, service.PlatformSora} {
		t.Run(platform, func(t *testing.T) {
			h, _, bindings, _ := newGrokMediaSlotHandler(t, false, false, platform)
			c, _ := grokMediaSlotContext(context.Background(), false)
			key, _ := middleware.GetAPIKeyFromContext(c)
			key.Group.Platform = platform
			price := 0.5
			key.Group.ModelPricing = []service.ChannelModelPricing{{Models: []string{"video"}, BillingMode: service.BillingModePerRequest, PerRequestPrice: &price}}
			subject, _ := middleware.GetAuthSubjectFromContext(c)
			taskID := platform + ":task"
			require.NoError(t, h.gatewayService.StoreGrokVideoPendingBilling(context.Background(), taskID, subject.UserID, key.ID, service.GrokVideoPendingBilling{Model: "video"}))
			// Queued/failed results do not consume the claim, even if they carry usage.
			require.Nil(t, prepareProviderVideoBilling(context.Background(), h, key, subject, taskID, &service.OpenAIForwardResult{Usage: service.OpenAIUsage{OutputTokens: 100}}))
			require.Empty(t, bindings.billed)
			completed := &service.OpenAIForwardResult{VideoCount: 1}
			for i := range 20 {
				bill := prepareProviderVideoBilling(context.Background(), h, key, subject, taskID, completed)
				if i == 0 {
					require.NotNil(t, bill)
					require.Equal(t, service.StableGrokVideoBillingRequestID(taskID), bill.RequestID)
					require.Zero(t, bill.VideoDurationSeconds)
					require.Zero(t, bill.Usage.OutputTokens)
				} else {
					require.Nil(t, bill)
				}
			}
			require.Len(t, bindings.billed, 1)
		})
	}
}

func TestSeedanceTokenCompletionWaitsForUsageBeforeClaim(t *testing.T) {
	h, _, bindings, _ := newGrokMediaSlotHandler(t, false, false, service.PlatformSeedance)
	c, _ := grokMediaSlotContext(context.Background(), false)
	key, _ := middleware.GetAPIKeyFromContext(c)
	key.Group.Platform = service.PlatformSeedance
	price := 0.000002
	key.Group.ModelPricing = []service.ChannelModelPricing{{Models: []string{"video"}, BillingMode: service.BillingModeToken, OutputPrice: &price}}
	subject, _ := middleware.GetAuthSubjectFromContext(c)
	taskID := "seedance:task"
	require.NoError(t, h.gatewayService.StoreGrokVideoPendingBilling(context.Background(), taskID, subject.UserID, key.ID, service.GrokVideoPendingBilling{Model: "video"}))
	result := &service.OpenAIForwardResult{VideoCount: 1}
	require.Nil(t, prepareProviderVideoBilling(context.Background(), h, key, subject, taskID, result))
	require.Empty(t, bindings.billed)
	result.Usage.OutputTokens = 123
	require.NotNil(t, prepareProviderVideoBilling(context.Background(), h, key, subject, taskID, result))
	require.Nil(t, prepareProviderVideoBilling(context.Background(), h, key, subject, taskID, result))
}

func TestProviderVideoRejectsMissingPricingBeforeSubmission(t *testing.T) {
	h, slots, _, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformWan)
	c, w := grokMediaSlotContext(context.Background(), true)
	key, _ := middleware.GetAPIKeyFromContext(c)
	key.Group.Platform = service.PlatformWan
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(`{"model":"wan2.6-t2v","prompt":"waves","seconds":5,"size":"1280x720"}`))
	h.ProviderVideos(c)
	require.Equal(t, 400, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "video_pricing_required")
	require.Zero(t, upstream.calls)
	slots.assertReleased(t)
}

// Single 1.75-second video sample for request and settlement tests.
func testReferenceVideoDataURL() string {
	box := func(kind string, payload []byte) []byte {
		head := binary.BigEndian.AppendUint32(nil, uint32(len(payload)+8))
		return append(append(head, kind...), payload...)
	}
	words := func(values ...uint32) []byte {
		var data []byte
		for _, value := range values {
			data = binary.BigEndian.AppendUint32(data, value)
		}
		return data
	}
	stts := box("stts", words(0, 1, 1, 1750))
	stsz := box("stsz", words(0, 1, 1))
	mdhd := box("mdhd", words(0, 0, 0, 1000, 1750, 0))
	hdlr := box("hdlr", append(words(0, 0), "vide"...))
	info := box("minf", box("stbl", append(stts, stsz...)))
	track := box("trak", box("mdia", append(append(mdhd, hdlr...), info...)))
	data := box("ftyp", []byte("isom\x00\x00\x00\x00"))
	data = append(data, box("mdat", []byte{1})...)
	data = append(data, box("moov", track)...)
	return "data:video/mp4;base64," + base64.StdEncoding.EncodeToString(data)
}

func TestVideoAPIPassthroughLifecycleForAllPlatforms(t *testing.T) {
	for _, platform := range []string{service.PlatformSeedance, service.PlatformWan, service.PlatformKling, service.PlatformSora} {
		for _, mode := range []string{service.VideoAPIModePassthrough, service.VideoAPIModeCustom} {
			t.Run(platform+"/"+mode, func(t *testing.T) {
				testVideoAPIPassthroughLifecycle(t, platform, mode, false, "", "", 0.04, 0.04)
			})
		}
	}
}

func TestVideoReferencePricingPassthroughLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, resolution, resultResolution string
		quotePrice, settledPrice           float64
	}{
		{"480p", "480p", "", 0.19, 0.19},
		{"720p", "720p", "", 0.31, 0.31},
		{"1080p", "1080p", "", 0.55, 0.55},
		{"upstream-default", "", "720p", 0.55, 0.31},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testVideoAPIPassthroughLifecycle(t, service.PlatformKling, service.VideoAPIModeCustom, true, tc.resolution, tc.resultResolution, tc.quotePrice, tc.settledPrice)
		})
	}
}

func testVideoAPIPassthroughLifecycle(t *testing.T, platform, mode string, tiered bool, resolution, resultResolution string, quotePrice, settledPrice float64) {
	h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false, platform)
	logs := &providerVideoUsageLogs{}
	credentials := map[string]any{"api_key": "owner-key", "base_url": "https://video.example/v1", service.VideoAPIModeCredential: mode}
	upstreamPath := "/v1/videos"
	if mode == service.VideoAPIModeCustom {
		upstreamPath = "/v2/video-generation"
		credentials[service.VideoAPIPathCredential] = upstreamPath
	}
	repo := grokMediaSlotRepo{openAIImagesFailoverAccountRepo: openAIImagesFailoverAccountRepo{accounts: []service.Account{{ID: 1, Platform: platform, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 50, GroupIDs: []int64{24}, Credentials: credentials}}}}
	billing := &service.BillingService{}
	h.gatewayService = service.NewOpenAIGatewayService(repo, logs, nil, nil, nil, nil, bindings, h.cfg, nil, service.NewConcurrencyService(slots), billing, nil, nil, upstream,
		&service.DeferredService{}, nil, nil, service.NewModelPricingResolver(nil, billing), nil, nil, nil, nil)
	ref := testReferenceVideoDataURL()
	body := `{"model":"omni-1.2-flash","prompt":"waves","duration":"8s","reference_images":[{"url":"https://example.com/a.png","role":"first_frame"}],"reference_videos":[{"url":"` + ref + `"},"` + ref + `"],"aspect_ratio":"9:16","custom_options":{"camera":"orbit"}}`
	if resolution != "" {
		body = strings.TrimSuffix(body, "}") + `,"resolution":"` + resolution + `"}`
	}
	statusBody := `{"id":"task-1","status":"in_progress","progress":17,"media_id":"media-1"}`
	upstream.call = func(req *http.Request, id int64) (*http.Response, error) {
		require.Equal(t, int64(1), id)
		require.Equal(t, "Bearer owner-key", req.Header.Get("Authorization"))
		if strings.HasSuffix(req.URL.Path, "/content") {
			require.Equal(t, upstreamPath+"/task-1/content", req.URL.Path)
			require.Equal(t, "bytes=0-3", req.Header.Get("Range"))
			return &http.Response{StatusCode: 206, Header: http.Header{"Content-Type": []string{"video/mp4"}, "Content-Range": []string{"bytes 0-3/10"}}, Body: io.NopCloser(strings.NewReader("data"))}, nil
		}
		response := statusBody
		if req.Method == http.MethodPost {
			require.Equal(t, upstreamPath, req.URL.Path)
			forwarded, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.Equal(t, body, string(forwarded))
			response = `{"id":"task-1","status":"queued","progress":0}`
		} else {
			require.Equal(t, upstreamPath+"/task-1", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(response))}, nil
	}
	contextFor := func(method, id, suffix string) (*gin.Context, *httptest.ResponseRecorder) {
		c, w := grokMediaSlotContext(context.Background(), method == http.MethodPost)
		key, _ := middleware.GetAPIKeyFromContext(c)
		key.Group.Platform, key.Group.RateMultiplier = platform, 1
		price, referencePrice := 0.2, 0.04
		if method != http.MethodPost {
			price, referencePrice = 0.9, 0
		}
		key.Group.ModelPricing = []service.ChannelModelPricing{{Platform: platform, Models: []string{"omni-1.2-flash"}, BillingMode: service.BillingModePerRequest, PerRequestPrice: &price, ReferenceVideoPricePerSecond: &referencePrice}}
		if tiered && method == http.MethodPost {
			low, middle, high := 0.19, 0.31, 0.55
			key.Group.ModelPricing[0].ReferenceVideoPricesPerSecond = map[string]*float64{"480p": &low, "720p": &middle, "1080p": &high}
		}
		payload := ""
		if method == http.MethodPost {
			payload = body
		}
		c.Request = httptest.NewRequest(method, "/v1/videos/"+id+suffix, strings.NewReader(payload))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "request_id", Value: id}}
		return c, w
	}
	c, w := contextFor(http.MethodPost, "", "")
	c.Request.URL.RawQuery = "quote=true"
	h.ProviderVideos(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.EqualValues(t, 3500, gjson.Get(w.Body.String(), "reference_video_duration_ms").Int())
	require.InDelta(t, quotePrice, gjson.Get(w.Body.String(), "reference_video_price_per_second").Float(), 1e-12)
	require.Equal(t, tiered && resolution == "", gjson.Get(w.Body.String(), "reference_video_price_is_upper_bound").Bool())
	require.InDelta(t, 3.5*quotePrice, gjson.Get(w.Body.String(), "reference_video_cost_usd").Float(), 1e-12)
	require.InDelta(t, 0.2+3.5*quotePrice, gjson.Get(w.Body.String(), "estimated_total_cost_usd").Float(), 1e-12)
	require.Zero(t, upstream.calls)
	require.Empty(t, bindings.pending)
	c, w = contextFor(http.MethodPost, "", "")
	h.ProviderVideos(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	id := gjson.Get(w.Body.String(), "id").String()
	endpoint, key, err := service.ParsePublicVideoTaskID(id)
	require.NoError(t, err)
	require.True(t, endpoint.IsVideoAPIPassthrough())
	if mode == service.VideoAPIModePassthrough {
		require.Equal(t, platform+":passthrough:task-1", key)
	}
	require.Empty(t, logs.logs)
	apiKey, _ := middleware.GetAPIKeyFromContext(c)
	pending, err := h.loadVideoTaskBilling(c.Request.Context(), key, apiKey.UserID, apiKey.ID)
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.NotNil(t, pending.ReferenceVideoBilling)
	require.InDelta(t, quotePrice, pending.ReferenceVideoBilling.PricePerSecond, 1e-12)
	// The task retains its protocol and collection after an account edit.
	credentials[service.VideoAPIModeCredential] = service.VideoAPIModeCustom
	credentials[service.VideoAPIPathCredential] = "/v3/videos"
	c, w = contextFor(http.MethodGet, id, "")
	h.ProviderVideos(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, int64(17), gjson.Get(w.Body.String(), "progress").Int())
	require.Equal(t, "media-1", gjson.Get(w.Body.String(), "media_id").String())
	c, w = contextFor(http.MethodGet, id, "")
	clientKey, _ := middleware.GetAPIKeyFromContext(c)
	clientKey.ID++
	before := upstream.calls
	h.ProviderVideos(c)
	require.Equal(t, 404, w.Code)
	require.Equal(t, before, upstream.calls)
	statusBody = `{"id":"task-1","status":"completed","progress":100,"url":"https://cdn.example/video.mp4","output":[{"url":"https://cdn.example/video.mp4"}],"media_id":"media-1"}`
	if resultResolution != "" {
		statusBody = strings.TrimSuffix(statusBody, "}") + `,"resolution":"` + resultResolution + `"}`
	}
	for range 2 {
		c, w = contextFor(http.MethodGet, id, "")
		h.ProviderVideos(c)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, "https://cdn.example/video.mp4", gjson.Get(w.Body.String(), "url").String())
		require.Equal(t, "https://cdn.example/video.mp4", gjson.Get(w.Body.String(), "output.0.url").String())
	}
	require.Len(t, logs.logs, 1)
	require.InDelta(t, 0.2+3.5*settledPrice, logs.logs[0].ActualCost, 1e-12)
	require.NotNil(t, logs.logs[0].ReferenceVideoDurationMs)
	require.EqualValues(t, 3500, *logs.logs[0].ReferenceVideoDurationMs)
	require.NotNil(t, logs.logs[0].ReferenceVideoCost)
	require.InDelta(t, 3.5*settledPrice, *logs.logs[0].ReferenceVideoCost, 1e-12)
	statusBody = `{"id":"task-1","status":"completed","progress":100,"url":"https://video.example` + upstreamPath + `/task-1/content"}`
	c, w = contextFor(http.MethodGet, id, "/content")
	c.Request.Header.Set("Range", "bytes=0-3")
	h.ProviderVideos(c)
	require.Equal(t, 206, w.Code, w.Body.String())
	require.Equal(t, "data", w.Body.String())
	require.Len(t, logs.logs, 1)
	require.Len(t, bindings.billed, 1)

	upstreamPath = "/v3/videos"
	c, w = contextFor(http.MethodPost, "", "")
	h.ProviderVideos(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NotEqual(t, id, gjson.Get(w.Body.String(), "id").String(), "two paths may reuse the same upstream ID")
	slots.assertReleased(t)
}
