package service

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestVideoTaskCaptureExtractsTextAndOnlyReferenceLinks(t *testing.T) {
	input := []byte(`{"content":[{"type":"text","text":"a landscape"},{"type":"video_url","video_url":{"url":"https://example.org/ref.mp4?signature=ok"}},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}],"input":{"reference_urls":["https://example.org/ref.png"]},"callback_url":"https://example.org/callback","negative_prompt":"blur"}`)
	captured := ParseVideoTaskInput("application/json", input)
	require.Equal(t, []string{"a landscape", "blur"}, captured.Prompts)
	require.Equal(t, []string{"https://example.org/ref.mp4?signature=ok", "https://example.org/ref.png"}, captured.References)
}

func TestVideoTaskCaptureMultipartOmitsUploadedFiles(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("prompt", "a windmill"))
	require.NoError(t, writer.WriteField("reference_video_url", "https://example.org/ref.mp4"))
	file, err := writer.CreateFormFile("video_file", "private.mp4")
	require.NoError(t, err)
	_, err = file.Write([]byte("https://example.org/file-content"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	require.Equal(t, VideoTaskInput{Prompts: []string{"a windmill"}, References: []string{"https://example.org/ref.mp4"}},
		ParseVideoTaskInput(writer.FormDataContentType(), body.Bytes()))
}

func TestVideoTaskParametersKeepFinalJSONAndOnlyReferenceURLs(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "https://example.org/videos?mode=fast&flag=a&flag=b&api_key=secret", nil)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer upstream-secret")
	parameters := captureVideoTaskParameters(req, []byte(`{
		"model_name":"upstream-video","prompt":"a landscape", "seed":9007199254740993,
		"parameters":{"duration":5,"watermark":false,"extra":{"lens":[24,null]}},
		"image":"aW1hZ2UtY29udGVudA==","image_tail":"file:///private/frame.png","input_image":"aW1hZ2U=",
		"image_list":[{"image_url":"https://example.org/ref.png?signature=ok","role":"first_frame"}],
		"reference_videos":["https://example.org/ref.mp4","data:video/mp4;base64,AAAA"],
		"content":[{"type":"image_url","image_url":{"url":"asset://ref-1"}}],
		"caption":"sample data:image/svg+xml,%3Csvg%3E here"
	}`))
	require.JSONEq(t, `{"query":{"mode":["fast"],"flag":["a","b"]},"body":{
		"model_name":"upstream-video","prompt":"a landscape", "seed":9007199254740993,
		"parameters":{"duration":5,"watermark":false,"extra":{"lens":[24,null]}},
		"image_list":[{"image_url":"https://example.org/ref.png?signature=ok","role":"first_frame"}],
		"reference_videos":["https://example.org/ref.mp4"],
		"content":[{"type":"image_url","image_url":{"url":"asset://ref-1"}}],
		"caption":"sample [MEDIA_DATA_OMITTED] here"
	}}`, string(parameters))
	detail, err := json.Marshal(VideoTaskDetail{UpstreamParameters: parameters})
	require.NoError(t, err)
	var restored VideoTaskDetail
	require.NoError(t, json.Unmarshal(detail, &restored))
	require.Contains(t, string(restored.UpstreamParameters), `"seed": 9007199254740993`)
	require.NotContains(t, string(detail), "upstream-secret")
}

func TestVideoTaskParametersKeepMultipartFieldsAndSkipFiles(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("model", "upstream-video"))
	require.NoError(t, writer.WriteField("tag", "a"))
	require.NoError(t, writer.WriteField("tag", "b"))
	require.NoError(t, writer.WriteField("reference_images[]", "https://example.org/ref.png"))
	require.NoError(t, writer.WriteField("options", `{"size":720,"image_url":"data:image/png;base64,AAAA"}`))
	file, err := writer.CreateFormFile("reference_images[]", "private.png")
	require.NoError(t, err)
	_, err = file.Write([]byte("private-file-content"))
	require.NoError(t, err)
	unnamed, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="prompt"; filename=""`},
	})
	require.NoError(t, err)
	_, err = unnamed.Write([]byte("private-unnamed-file-content"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	req, err := http.NewRequest(http.MethodPost, "https://example.org/videos", nil)
	require.NoError(t, err)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	parameters := captureVideoTaskParameters(req, body.Bytes())
	require.JSONEq(t, `{"body":{"model":["upstream-video"],"tag":["a","b"],"reference_images[]":["https://example.org/ref.png"],"options":["{\"size\":720}"]}}`, string(parameters))
	require.Empty(t, ParseVideoTaskInput(writer.FormDataContentType(), body.Bytes()).Prompts)
}

func TestVideoTaskStatusEndpoints(t *testing.T) {
	for _, tt := range []struct {
		platform, key, payload string
	}{
		{PlatformGrok, "request-id", `{"status":"done","video":{"url":"https://example.org/grok.mp4"}}`},
		{PlatformOpenAI, "seedance:task-id", `{"status":"succeeded","content":{"video_url":"https://example.org/seedance.mp4"}}`},
		{PlatformWan, "wan:task-id", `{"output":{"task_status":"SUCCEEDED","video_url":"https://example.org/wan.mp4"}}`},
		{PlatformKling, "kling:text2video:task-id", `{"data":{"task_status":"succeed","task_result":{"videos":[{"url":"https://example.org/kling.mp4"}]}}}`},
		{PlatformSora, "sora:task-id", `{"status":"completed"}`},
		{PlatformKling, "kling:passthrough:task-id", `{"status":"complete","output":[{"url":"https://example.org/passthrough.mp4"}]}`},
	} {
		t.Run(tt.key, func(t *testing.T) {
			endpoint, err := VideoTaskStatusEndpoint(tt.platform, tt.key)
			require.NoError(t, err)
			task := VideoTask{Platform: tt.platform, TaskKey: tt.key, Status: VideoTaskSucceeded}
			downloadEndpoint, downloadable := task.DownloadEndpoint(true)
			require.True(t, downloadable)
			require.Equal(t, endpoint, downloadEndpoint)
			observation := ParseVideoTaskObservation(endpoint, []byte(tt.payload), time.Now())
			require.Equal(t, VideoTaskSucceeded, observation.Status)
			require.NotNil(t, observation.FinishedAt)
			if tt.platform != PlatformSora {
				require.Len(t, observation.ResultURLs, 1)
			}
		})
	}
}

func TestVideoTaskDownloadEndpointRejectsUnavailableContent(t *testing.T) {
	for _, tt := range []struct {
		name, status, key string
		retained          bool
	}{
		{"expired details", VideoTaskSucceeded, "sora:task-id", false},
		{"still generating", VideoTaskInProgress, "sora:task-id", true},
		{"failed", VideoTaskFailed, "sora:task-id", true},
		{"missing key", VideoTaskSucceeded, "", true},
		{"invalid key", VideoTaskSucceeded, "sora:", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			task := VideoTask{Platform: PlatformSora, TaskKey: tt.key, Status: tt.status}
			_, downloadable := task.DownloadEndpoint(tt.retained)
			require.False(t, downloadable)
		})
	}
}

func TestVideoTaskObservationUsesUpstreamProgressAndTime(t *testing.T) {
	observedAt := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	active := ParseVideoTaskObservation("wan_status", []byte(`{"output":{"task_status":"RUNNING","progress":27}}`), observedAt)
	require.Equal(t, VideoTaskInProgress, active.Status)
	require.NotNil(t, active.Progress)
	require.Equal(t, 27, *active.Progress)
	require.Nil(t, ParseVideoTaskObservation("wan_status", []byte(`{"output":{"task_status":"RUNNING"}}`), observedAt).Progress)
	finished := ParseVideoTaskObservation("kling_omni_status", []byte(`{"data":{"task_status":"succeed","updated_at":1767225600000,"task_result":{"videos":[{"url":"https://example.org/video.mp4"}]}}}`), observedAt)
	require.Equal(t, VideoTaskSucceeded, finished.Status)
	require.NotNil(t, finished.FinishedAt)
	require.True(t, time.Unix(1767225600, 0).Equal(*finished.FinishedAt))
	require.Equal(t, []string{"https://example.org/video.mp4"}, finished.ResultURLs)
}
