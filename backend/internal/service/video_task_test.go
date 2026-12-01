package service

import (
	"bytes"
	"mime/multipart"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestVideoTaskCaptureExtractsTextAndOnlyReferenceLinks(t *testing.T) {
	input := []byte(`{"content":[{"type":"text","text":"a landscape"},{"type":"video_url","video_url":{"url":"https://example.org/ref.mp4?signature=ok"}},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}],"callback_url":"https://example.org/callback","negative_prompt":"blur"}`)
	captured := ParseVideoTaskInput("application/json", input)
	require.Equal(t, []string{"a landscape", "blur"}, captured.Prompts)
	require.Equal(t, []string{"https://example.org/ref.mp4?signature=ok"}, captured.References)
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
			observation := ParseVideoTaskObservation(endpoint, []byte(tt.payload), time.Now())
			require.Equal(t, VideoTaskSucceeded, observation.Status)
			require.NotNil(t, observation.FinishedAt)
			if tt.platform != PlatformSora {
				require.Len(t, observation.ResultURLs, 1)
			}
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
