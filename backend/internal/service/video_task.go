package service

import (
	"bytes"
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const (
	VideoTaskInProgress = "in_progress"
	VideoTaskSucceeded  = "succeeded"
	VideoTaskFailed     = "failed"
)

type VideoTaskInput struct {
	Prompts    []string `json:"prompts"`
	References []string `json:"references"`
}

type VideoTaskObservation struct {
	Status                string
	Progress              *int
	FinishedAt            *time.Time
	ResultURLs            []string
	Failure               string
	StoredResult          bool
	UnconfirmedSubmission bool
}

type VideoTaskDetail struct {
	Original           VideoTaskInput      `json:"original"`
	Upstream           VideoTaskInput      `json:"upstream"`
	UpstreamParameters VideoTaskParameters `json:"upstream_parameters,omitempty"`
	Results            []string            `json:"results"`
	Failure            string              `json:"failure,omitempty"`
	StoredResult       bool                `json:"stored_result,omitempty"`
}

type VideoTask struct {
	ID             int64                    `json:"id"`
	UserID         int64                    `json:"user_id"`
	Owner          string                   `json:"owner"`
	GroupID        *int64                   `json:"group_id"`
	GroupName      string                   `json:"group_name"`
	Model          string                   `json:"model"`
	Platform       string                   `json:"platform"`
	TaskID         string                   `json:"task_id"`
	Status         string                   `json:"status"`
	Progress       *int                     `json:"progress"`
	SubmittedAt    time.Time                `json:"submitted_at"`
	FinishedAt     *time.Time               `json:"finished_at"`
	EstimatedCost  *float64                 `json:"estimated_cost"`
	ActualCost     *float64                 `json:"actual_cost"`
	Detail         *VideoTaskDetail         `json:"detail,omitempty"`
	CanDownload    bool                     `json:"can_download,omitempty"`
	APIKeyID       int64                    `json:"-"`
	AccountID      int64                    `json:"-"`
	SubscriptionID *int64                   `json:"-"`
	TaskKey        string                   `json:"-"`
	BillingID      string                   `json:"-"`
	Snapshot       *GrokVideoPendingBilling `json:"-"`
	PollLeaseUntil *time.Time               `json:"-"`
}

type VideoTaskFilter struct {
	UserID    *int64
	UserEmail string
	GroupID   *int64
	Model     string
	TaskID    string
	Status    string
	From      *time.Time
	To        *time.Time
	Limit     int
	Offset    int
}

type VideoTaskGroup struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type VideoTaskOptions struct {
	Models []string         `json:"models"`
	Groups []VideoTaskGroup `json:"groups"`
}

type VideoTaskRepository interface {
	Create(context.Context, *VideoTask) (int64, error)
	UpdateDispatch(context.Context, *VideoTask) error
	Accept(context.Context, *VideoTask) error
	Observe(context.Context, int64, VideoTaskObservation) (string, error)
	Find(context.Context, int64, *int64) (*VideoTask, error)
	FindByKey(context.Context, int64, int64, string) (*VideoTask, error)
	List(context.Context, VideoTaskFilter) ([]VideoTask, int64, error)
	Options(context.Context, *int64) (VideoTaskOptions, error)
	ClaimPoll(context.Context) (*VideoTask, error)
	EndPoll(context.Context, *VideoTask, bool, *float64, time.Duration) error
	PruneDetails(context.Context) error
}

func VideoTaskStatusEndpoint(platform, key string) (GrokMediaEndpoint, error) {
	if platform == PlatformGrok {
		return GrokMediaEndpointVideoStatus, validateUpstreamPathSegment("video ID", key)
	}
	endpoint, _, err := ParsePublicVideoTaskID(PublicVideoTaskID(key))
	return endpoint, err
}

func (t *VideoTask) DownloadEndpoint(hasRetainedDetail bool) (GrokMediaEndpoint, bool) {
	if t.Status != VideoTaskSucceeded || !hasRetainedDetail || t.TaskKey == "" {
		return "", false
	}
	endpoint, err := VideoTaskStatusEndpoint(t.Platform, t.TaskKey)
	return endpoint, err == nil
}

func DisplayVideoTaskID(platform, key string, unified bool) string {
	if unified {
		return PublicVideoTaskID(key)
	}
	if platform == PlatformGrok {
		return key
	}
	endpoint, err := VideoTaskStatusEndpoint(platform, key)
	if err != nil {
		return key
	}
	if endpoint.IsSeedance() {
		return strings.TrimPrefix(key, "seedance:")
	}
	if endpoint.IsVideoAPIPassthrough() {
		_, id, _ := parseVideoAPIPassthroughTaskKey(key)
		return id
	}
	return videoProviderTaskID(endpoint, key)
}

const maxVideoTaskField = 64 << 10

var videoTaskInlineMedia = regexp.MustCompile(`(?i)data:(?:video|audio|image)/[a-z0-9.+-]+(?:;[a-z0-9=.+%-]+)*,[^\s"'<>]+`)

type videoTaskCaptureKey struct{}

type VideoTaskCapture struct {
	Dispatch       func(context.Context, VideoTaskInput, VideoTaskParameters) error
	Observation    VideoTaskObservation
	BackgroundPoll bool
}

func (o *VideoTaskObservation) ApplyResult(result *OpenAIForwardResult) {
	if result == nil || o.Status == VideoTaskSucceeded || o.Status == VideoTaskFailed {
		return
	}
	switch {
	case result.VideoFailed:
		o.Status = VideoTaskFailed
	case result.VideoCount > 0:
		o.Status = VideoTaskSucceeded
	default:
		return
	}
	now := time.Now()
	o.FinishedAt = &now
}

func WithVideoTaskCapture(ctx context.Context, capture *VideoTaskCapture) context.Context {
	return context.WithValue(ctx, videoTaskCaptureKey{}, capture)
}

func captureVideoDispatch(ctx context.Context, req *http.Request, body []byte) error {
	capture, _ := ctx.Value(videoTaskCaptureKey{}).(*VideoTaskCapture)
	if capture == nil || capture.Dispatch == nil || len(body) == 0 {
		return nil
	}
	contentType := req.Header.Get("Content-Type")
	return capture.Dispatch(ctx, ParseVideoTaskInput(contentType, body), captureVideoTaskParameters(req, body))
}

func captureVideoObservation(ctx context.Context, endpoint GrokMediaEndpoint, taskKey string, body []byte, storedURL string) {
	capture, _ := ctx.Value(videoTaskCaptureKey{}).(*VideoTaskCapture)
	if capture == nil {
		return
	}
	if len(body) > 0 {
		capture.Observation = ParseVideoTaskObservation(endpoint, body, time.Now())
		if endpoint.IsVideoAPIPassthrough() {
			capture.Observation.ResultURLs = slices.DeleteFunc(capture.Observation.ResultURLs, func(link string) bool {
				return isVideoAPIPassthroughContentLink(link, taskKey)
			})
		}
	}
	if storedURL = videoTaskURL(storedURL); storedURL != "" {
		capture.Observation.ResultURLs = []string{storedURL}
		capture.Observation.StoredResult = true
	}
}

func ParseVideoTaskInput(contentType string, body []byte) VideoTaskInput {
	input := VideoTaskInput{Prompts: []string{}, References: []string{}}
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if mediaType != "multipart/form-data" {
		if gjson.ValidBytes(body) {
			input.collect(gjson.ParseBytes(body), "", 0)
		}
		return input
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		part, err := reader.NextPart()
		if err != nil {
			break
		}
		if name := videoTaskFormField(part); name != "" {
			field := strings.TrimSuffix(name, "[]")
			value, err := io.ReadAll(io.LimitReader(part, maxVideoTaskField))
			if err == nil {
				if gjson.ValidBytes(value) && (value[0] == '[' || value[0] == '{') {
					input.collect(gjson.ParseBytes(value), field, 0)
				} else {
					input.add(field, string(value))
				}
			}
		}
		_ = part.Close()
	}
	return input
}

func (i *VideoTaskInput) collect(value gjson.Result, field string, depth int) {
	if depth > 12 || len(i.Prompts) >= 8 && len(i.References) >= 32 {
		return
	}
	if value.Type == gjson.String {
		i.add(field, value.Str)
		return
	}
	if !value.IsObject() && !value.IsArray() {
		return
	}
	value.ForEach(func(key, item gjson.Result) bool {
		name := field
		if value.IsObject() {
			name = key.Str
		}
		if name != "callback_url" {
			i.collect(item, name, depth+1)
		}
		return true
	})
}

func (i *VideoTaskInput) add(field, value string) {
	switch field {
	case "prompt", "negative_prompt", "negativePrompt", "text", "positive_prompt", "prompt_2", "prompt_text":
		if strings.TrimSpace(value) == "" || len(i.Prompts) >= 8 {
			return
		}
		value = boundedImageText(value, maxVideoTaskField)
		if strings.Contains(strings.ToLower(value), "data:") {
			value = videoTaskInlineMedia.ReplaceAllString(value, "[MEDIA_DATA_OMITTED]")
		}
		i.Prompts = append(i.Prompts, value)
	default:
		if isVideoTaskMediaField(field) {
			i.References = appendVideoTaskURL(i.References, value)
		}
	}
}

func appendVideoTaskURL(urls []string, value string) []string {
	value = videoTaskURL(value)
	if value == "" || len(urls) >= 32 {
		return urls
	}
	for _, existing := range urls {
		if existing == value {
			return urls
		}
	}
	return append(urls, value)
}

func videoTaskURL(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 8192 {
		return ""
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return strings.Clone(value)
}

func ParseVideoTaskObservation(endpoint GrokMediaEndpoint, body []byte, now time.Time) VideoTaskObservation {
	var out VideoTaskObservation
	root := gjson.ParseBytes(body)
	prefix := ""
	switch endpoint.VideoProvider() {
	case PlatformKling:
		prefix = "data."
	case PlatformWan:
		prefix = "output."
	}
	statusPath := "status"
	if prefix != "" && !endpoint.IsVideoAPIPassthrough() {
		statusPath = prefix + "task_status"
	}
	switch strings.ToLower(strings.TrimSpace(root.Get(statusPath).Str)) {
	case "done", "complete", "completed", "succeeded", "success", "succeed":
		out.Status = VideoTaskSucceeded
	case "failed", "task_failed", "fail", "error", "expired", "canceled", "cancelled", "aborted", "rejected":
		out.Status = VideoTaskFailed
		out.Failure = boundedImageText(firstNonEmpty(root.Get(prefix+"task_status_msg").Str, root.Get(prefix+"message").Str,
			root.Get("error.message").Str, root.Get("error").Str, root.Get(statusPath).Str), 500)
	case "queued", "pending", "submitted", "running", "processing", "in_progress", "created", "queueing":
		out.Status = VideoTaskInProgress
	}
	if endpoint.IsVideoAPIPassthrough() {
		prefix = ""
	}
	for _, path := range []string{prefix + "progress", prefix + "progress_percent", prefix + "progress_percentage"} {
		progress := root.Get(path)
		if progress.Type != gjson.Number && progress.Type != gjson.String {
			continue
		}
		value, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(progress.String()), "%"), 64)
		if err == nil && value >= 0 && value <= 100 {
			percent := int(value)
			out.Progress = &percent
			break
		}
	}
	if out.Status != VideoTaskSucceeded && out.Status != VideoTaskFailed {
		return out
	}
	finished := now
	for _, key := range []string{"completed_at", "finished_at", "end_time", "end_at", "updated_at"} {
		if value := videoTaskTime(root.Get(prefix + key)); !value.IsZero() && !value.After(now) {
			finished = value
			break
		}
	}
	out.FinishedAt = &finished
	if out.Status == VideoTaskSucceeded {
		for _, path := range []string{"url", "video_url", "video.url", "content.video_url", "output.video_url", "output.results.video_url", "metadata.video_url"} {
			out.ResultURLs = appendVideoTaskResultURL(out.ResultURLs, root.Get(path).Str)
		}
		for _, path := range []string{"data", "output", "output.results", "data.task_result.videos", "videos"} {
			if items := root.Get(path); items.IsArray() {
				items.ForEach(func(_, item gjson.Result) bool {
					out.ResultURLs = appendVideoTaskResultURL(out.ResultURLs, item.Get("url").Str)
					out.ResultURLs = appendVideoTaskResultURL(out.ResultURLs, item.Get("video_url").Str)
					return len(out.ResultURLs) < 32
				})
			}
		}
	}
	return out
}

func appendVideoTaskResultURL(urls []string, value string) []string {
	if isVideoAPIContentEndpoint(value) {
		return urls
	}
	return appendVideoTaskURL(urls, value)
}

func videoTaskTime(value gjson.Result) time.Time {
	epoch, err := strconv.ParseInt(value.String(), 10, 64)
	if err == nil && epoch > 0 {
		if epoch >= 1e12 {
			return time.UnixMilli(epoch)
		}
		return time.Unix(epoch, 0)
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07:00"} {
		if timestamp, err := time.Parse(layout, value.String()); err == nil {
			return timestamp
		}
	}
	return time.Time{}
}
