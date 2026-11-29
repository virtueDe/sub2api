package service

import (
	"context"
	"encoding/json"
	"regexp"

	"github.com/tidwall/gjson"
)

type videoDiagnosticCaptureKey struct{}

var (
	videoDiagnosticDataURI = regexp.MustCompile(`(?i)data:(?:video|audio)/[a-z0-9.+-]+(?:;[a-z0-9=.+-]+)*;base64,[a-z0-9+/_-]+={0,2}`)
	videoDiagnosticProxy   = regexp.MustCompile(`^/(?:v1/)?videos/[^/?#\\]+/content$`)
)

// Video capture has its own context key because the image capture also marks
// requests for image billing. Both feed the existing usage and Ops details.
func WithVideoDiagnosticCapture(ctx context.Context, userID int64, contentType string, body []byte) context.Context {
	settings, _ := ctx.Value(imageDiagnosticSettingsKey{}).(*SettingService)
	if !settings.IsImageDiagnosticUserEnabled(ctx, userID) {
		return ctx
	}
	return context.WithValue(ctx, videoDiagnosticCaptureKey{}, newAuthorizedGenerationCapture(userID, contentType, body, true))
}

func videoDiagnosticCaptureFromContext(ctx context.Context) *ImageGenerationCapture {
	capture, _ := ctx.Value(videoDiagnosticCaptureKey{}).(*ImageGenerationCapture)
	return capture
}

func HasVideoDiagnosticCapture(ctx context.Context) bool {
	return videoDiagnosticCaptureFromContext(ctx) != nil
}

func VideoDiagnosticSnapshot(ctx context.Context, userID int64) json.RawMessage {
	detail := videoDiagnosticCaptureFromContext(ctx).Snapshot()
	encoded, _ := ImageGenerationDetailJSONForUser(detail, userID).(string)
	return json.RawMessage(encoded)
}

// The pending snapshot is read only after matching the task's user and API key.
// A lookup must also be opted in before it can use the saved create details.
func RestoreVideoDiagnosticSnapshot(ctx context.Context, data json.RawMessage) {
	capture := videoDiagnosticCaptureFromContext(ctx)
	if capture == nil || len(data) == 0 || len(data) > imageDetailMaxBytes {
		return
	}
	detail, err := ParseImageGenerationDetail(string(data))
	if err != nil || detail == nil {
		return
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.detail.Prompt = detail.Prompt
	capture.detail.RequestParams = detail.RequestParams
	capture.detail.Truncated = capture.detail.Truncated || detail.Truncated
}

func videoDiagnosticField(key string) bool {
	switch key {
	case "model_name", "duration", "seconds", "resolution", "mode", "ratio", "fps", "frames", "generate_audio", "sound",
		"watermark", "camera_fixed", "cfg_scale", "parameters":
		return true
	default:
		return videoDiagnosticReference(key)
	}
}

func videoDiagnosticReference(key string) bool {
	switch key {
	case "video", "video_url", "audio_url", "input_reference", "reference_image", "reference_images", "reference_video", "reference_videos",
		"first_frame_image", "last_frame_image", "end_frame", "img_url", "first_frame_url", "last_frame_url", "image_tail":
		return true
	}
	return false
}

func diagnosticVideoResultURL(value string) string {
	if len(value) <= 2048 && len(value) > 0 && value[0] == '/' && videoDiagnosticProxy.MatchString(value) {
		return boundedImageText(value, 2048)
	}
	return diagnosticImageURL(value)
}

// ObserveVideoDiagnosticResponse only sees task JSON, including the status that
// precedes an authenticated content download. The download body is never read here.
func ObserveVideoDiagnosticResponse(ctx context.Context, body []byte) {
	capture := videoDiagnosticCaptureFromContext(ctx)
	if capture == nil {
		return
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	if len(body) > imageCaptureFrameBytes {
		capture.detail.Truncated = true
		return
	}
	if !json.Valid(body) {
		return
	}
	root := parseRawJSONView(body)
	for _, path := range []string{
		"metadata.video_url", "content.video_url", "output.video_url", "output.results.video_url", "video.url", "video_url", "url",
	} {
		capture.addDiagnosticVideoResult(root.Get(path))
	}
	for _, path := range []string{"data.task_result.videos", "videos", "data", "output", "output.results"} {
		items := root.Get(path)
		if !items.IsArray() {
			continue
		}
		count := 0
		items.ForEach(func(_, item gjson.Result) bool {
			count++
			if count > 16 {
				capture.detail.Truncated = true
				return false
			}
			capture.addDiagnosticVideoResult(item.Get("video_url"))
			capture.addDiagnosticVideoResult(item.Get("url"))
			return true
		})
	}
}

func observeVideoDiagnosticLink(ctx context.Context, link string) {
	if capture := videoDiagnosticCaptureFromContext(ctx); capture != nil {
		capture.mu.Lock()
		defer capture.mu.Unlock()
		capture.addDiagnosticVideoURL(link)
	}
}

func (c *ImageGenerationCapture) addDiagnosticVideoResult(value gjson.Result) {
	if value.Type != gjson.String || len(value.Raw) > 2050 {
		return
	}
	c.addDiagnosticVideoURL(value.Str)
}

func (c *ImageGenerationCapture) addDiagnosticVideoURL(value string) {
	link := diagnosticVideoResultURL(value)
	if link == "" {
		return
	}
	for _, entry := range c.detail.Images {
		if entry.URL == link {
			return
		}
	}
	if len(c.detail.Images) >= 16 {
		c.detail.Truncated = true
		return
	}
	c.detail.Images = append(c.detail.Images, GeneratedImage{URL: link, MimeType: "video/mp4"})
}
