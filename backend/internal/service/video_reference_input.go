package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	videoReferenceByteLimit  = 64 << 20
	videoReferenceCountLimit = 8
)

var referenceVideoHTTP = newReferenceVideoHTTPClient()

func newReferenceVideoHTTPClient() *http.Client {
	client := newImageDownloadHTTPClient(nil)
	client.Timeout = 15 * time.Second
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || len(via) >= 5 {
			return errors.New("invalid reference video redirect")
		}
		return nil
	}
	return client
}

type referenceVideoSource struct {
	path       string
	value      string
	allowImage bool
}

// Only inspect schema fields that can carry a source video. In particular, an
// output duration, first frame, and arbitrary callback URL are never metered.
func videoReferenceSources(body []byte, root string, unified bool) ([]referenceVideoSource, error) {
	doc := gjson.ParseBytes(body)
	if !gjson.ValidBytes(body) || !doc.IsObject() {
		return nil, errors.New("invalid reference video JSON")
	}
	if _, conflict := requestmodel.ConflictingField("application/json", body); conflict {
		return nil, errors.New("conflicting reference video JSON fields")
	}
	var sources []referenceVideoSource
	var parseErr error
	add := func(path string, allowImage bool) {
		value := doc.Get(path)
		if !value.Exists() || value.Type == gjson.Null || value.String() == "" {
			return
		}
		if value.Type != gjson.String {
			parseErr = errors.New("reference video URL or upload is required")
			return
		}
		sources = append(sources, referenceVideoSource{root + path, value.String(), allowImage})
	}
	addObject := func(path string, value gjson.Result, allowImage bool, fields ...string) {
		if value.Type == gjson.String {
			add(path, allowImage)
			return
		}
		var found bool
		for _, field := range fields {
			if v := value.Get(field); v.Type == gjson.String && v.String() != "" {
				add(path+"."+field, allowImage)
				if found {
					parseErr = errors.New("reference video must specify a single source")
					return
				}
				found = true
			}
		}
		if !found {
			parseErr = errors.New("reference video has no accessible URL")
		}
	}
	addArray := func(path string, allowImage bool, fields ...string) {
		value := doc.Get(path)
		if !value.Exists() || value.Type == gjson.Null {
			return
		}
		if !value.IsArray() {
			parseErr = fmt.Errorf("%s must be an array", path)
			return
		}
		for i, item := range value.Array() {
			itemPath := fmt.Sprintf("%s.%d", path, i)
			addObject(itemPath, item, allowImage, fields...)
		}
	}
	for _, path := range []string{"video", "reference_video", "input.video"} {
		if value := doc.Get(path); value.Exists() && value.Type != gjson.Null {
			addObject(path, value, false, "video_url.url", "url", "video_url", "id", "video_id")
		}
	}
	for _, path := range []string{"video_url", "video_id", "input.video_url", "input.video_id", "reference_video_url", "source_video_url", "source_video_id", "remix_video_id"} {
		add(path, false)
	}
	addArray("reference_videos", false, "video_url.url", "url", "video_url", "id", "video_id")
	addArray("input.reference_video_urls", false, "url")
	addArray("input.reference_urls", true, "url")
	addArray("video_urls", false, "url", "video_url")
	addArray("input.video_urls", false, "url", "video_url")
	addArray("video_list", false, "video_url", "url", "video_id")
	for _, list := range []string{"content", "input.media", "input.reference_media"} {
		for i, value := range doc.Get(list).Array() {
			mediaType := strings.ToLower(firstNonEmpty(value.Get("type").String(), value.Get("media_type").String()))
			switch mediaType {
			case "video", "video_url", "reference_video", "ref_video":
				path := fmt.Sprintf("%s.%d", list, i)
				addObject(path, value, false, "video_url.url", "url", "video_url", "video", "video_id")
			}
		}
	}
	if ref := doc.Get("input_reference"); ref.IsObject() {
		switch strings.ToLower(ref.Get("type").String()) {
		case "video", "video_url", "reference_video":
			addObject("input_reference", ref, false, "video_url.url", "url", "video_url", "video_id")
		}
	} else {
		add("input_reference", true)
	}
	if unified {
		if value := doc.Get("metadata"); value.IsObject() {
			extra, err := videoReferenceSources([]byte(value.Raw), root+"metadata.", false)
			if err != nil {
				return nil, err
			}
			sources = append(sources, extra...)
		}
	}
	return sources, parseErr
}

// Common URL lists are translated by native adapters. Vendor-specific
// reference options are passed using metadata.
func unifiedVideoReferenceURLs(fields []byte) ([]string, error) {
	list := gjson.GetBytes(fields, "reference_videos")
	if !list.IsArray() {
		// Multipart native adapters support URL lists in JSON metadata; they
		// cannot translate a native provider's arbitrary multipart field.
		return nil, nil
	}
	urls := make([]string, 0, len(list.Array()))
	for _, item := range list.Array() {
		url := item.String()
		if item.IsObject() {
			url = firstNonEmpty(item.Get("video_url.url").String(), item.Get("url").String(), item.Get("video_url").String())
		}
		if strings.TrimSpace(url) == "" || (item.Type != gjson.String && !item.IsObject()) {
			return nil, errors.New("reference_videos requires video URLs")
		}
		urls = append(urls, url)
	}
	return urls, nil
}

type referenceVideoMeter struct {
	ctx          context.Context
	uploader     *ImageResultUploader
	duration     int64
	count        int
	bytes        int64
	cache        map[string]referenceVideoMeasurement
	verifiedURLs []string
	quoteOnly    bool
}

type referenceVideoMeasurement struct {
	url          string
	milliseconds int64
}

func (m *referenceVideoMeter) meter(data []byte, allowImage bool) (int64, error) {
	m.bytes += int64(len(data))
	if m.bytes > videoReferenceByteLimit {
		return 0, errors.New("reference media exceeds the 64 MiB request limit")
	}
	if allowImage && strings.HasPrefix(http.DetectContentType(data), "image/") {
		return 0, nil
	}
	duration, err := mp4ReferenceDuration(data)
	if err == nil {
		m.count++
		m.duration += duration
		if m.count > videoReferenceCountLimit || m.duration > maxReferenceVideoMilliseconds {
			return 0, errors.New("reference videos exceed the count or duration limit")
		}
	}
	return duration, err
}

func (m *referenceVideoMeter) fetch(source string, allowImage bool) (string, error) {
	if cached, ok := m.cache[source]; ok {
		// Explicit video fields must reject image data already seen in a mixed field.
		if cached.milliseconds == 0 && !allowImage {
			return "", errReferenceVideoDuration
		}
		if cached.milliseconds > 0 {
			m.verifiedURLs = append(m.verifiedURLs, cached.url)
			m.duration += cached.milliseconds
			m.count++
			if m.count > videoReferenceCountLimit || m.duration > maxReferenceVideoMilliseconds {
				return "", errors.New("reference videos exceed the count or duration limit")
			}
		}
		return cached.url, nil
	}

	var data []byte
	if strings.HasPrefix(strings.ToLower(source), "data:") {
		header, encoded, ok := strings.Cut(source, ",")
		if !ok || !strings.HasSuffix(strings.ToLower(header), ";base64") {
			return "", errors.New("invalid reference media data URL")
		}
		var err error
		data, err = decodeMediaBase64(m.ctx, encoded, videoReferenceByteLimit-m.bytes)
		if err != nil {
			return "", errors.New("cannot decode reference media data URL")
		}
	} else {
		req, err := http.NewRequestWithContext(m.ctx, http.MethodGet, source, nil)
		if err != nil || req.URL.Scheme != "https" || req.URL.Host == "" || req.URL.User != nil {
			return "", errors.New("reference video requires a public HTTPS URL, MP4/MOV data URL, or file upload")
		}
		resp, err := referenceVideoHTTP.Do(req)
		if err != nil {
			return "", errors.New("cannot download reference media")
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("reference media returned HTTP %d", resp.StatusCode)
		}
		data, err = httputil.ReadLimitedBodyWithBudget(m.ctx, resp.Body, resp.ContentLength, videoReferenceByteLimit-m.bytes)
		if err != nil {
			return "", errors.New("cannot read reference media within the download limit")
		}
	}
	duration, err := m.meter(data, allowImage)
	if err != nil {
		return "", err
	}
	if m.quoteOnly || strings.HasPrefix(strings.ToLower(source), "data:") {
		if duration > 0 {
			m.verifiedURLs = append(m.verifiedURLs, source)
		}
		m.cache[source] = referenceVideoMeasurement{source, duration}
		return source, nil
	}
	if m.uploader == nil || m.uploader.storage == nil {
		return "", errors.New("configure media object storage to submit metered reference video URLs")
	}
	mimeType, ext := http.DetectContentType(data), ""
	if duration > 0 {
		mimeType, ext, err = generatedVideoType(data, "")
	} else {
		ext = extensionForContentType(mimeType)
	}
	if err != nil {
		return "", err
	}
	// The bytes seen by the upstream must equal the bytes used to quote the request.
	objectKey := fmt.Sprintf("%sreference-videos/%x%s", m.uploader.prefix, sha256.Sum256(data), ext)
	link, err := m.uploader.storage.Save(m.ctx, objectKey, mimeType, data)
	if err != nil {
		return "", errors.New("cannot store verified reference video")
	}
	if duration > 0 {
		m.verifiedURLs = append(m.verifiedURLs, link)
	}
	m.cache[source] = referenceVideoMeasurement{link, duration}
	return link, nil
}

func (m *referenceVideoMeter) rewriteJSON(body []byte, unified bool) ([]byte, error) {
	sources, err := videoReferenceSources(body, "", unified)
	if err != nil {
		return nil, err
	}
	for _, source := range sources {
		link, err := m.fetch(source.value, source.allowImage)
		if err != nil {
			return nil, err
		}
		if link != source.value {
			body, err = sjson.SetBytes(body, source.path, link)
			if err != nil {
				return nil, err
			}
		}
	}
	return body, nil
}

func multipartReferenceVideoField(name string) bool {
	field, _, _ := strings.Cut(name, "[")
	switch field {
	case "video", "video_url", "video_id", "reference_video", "reference_video_url", "reference_videos",
		"source_video_url", "source_video_id", "remix_video_id", "video_urls", "video_list":
		return true
	default:
		return false
	}
}

func (m *referenceVideoMeter) rewriteMultipart(body []byte, boundary string, unified bool) ([]byte, string, error) {
	var rewritten bytes.Buffer
	writer := multipart.NewWriter(&rewritten)
	if err := writer.SetBoundary(boundary); err != nil {
		return nil, "", err
	}
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", err
		}
		out, err := writer.CreatePart(part.Header)
		if err != nil {
			return nil, "", err
		}
		name := part.FormName()
		videoField := multipartReferenceVideoField(name)
		switch {
		case name == "input_reference" || videoField:
			data, err := io.ReadAll(io.LimitReader(part, videoReferenceByteLimit+1))
			if err != nil {
				return nil, "", err
			}
			if part.FileName() != "" {
				if _, err = m.meter(data, name == "input_reference"); err != nil {
					return nil, "", err
				}
			} else if name == "reference_videos" && gjson.ValidBytes(data) && gjson.ParseBytes(data).IsArray() {
				wrapped := append(append([]byte(`{"reference_videos":`), data...), '}')
				rewritten, err := m.rewriteJSON(wrapped, false)
				if err != nil {
					return nil, "", err
				}
				data = []byte(gjson.GetBytes(rewritten, "reference_videos").Raw)
			} else {
				link, err := m.fetch(string(data), name == "input_reference")
				if err != nil {
					return nil, "", err
				}
				data = []byte(link)
			}
			if _, err = out.Write(data); err != nil {
				return nil, "", err
			}
		case name == "metadata" && unified && part.FileName() == "":
			data, err := io.ReadAll(io.LimitReader(part, videoReferenceByteLimit+1))
			if err != nil {
				return nil, "", err
			}
			data, err = m.rewriteJSON(data, false)
			if err != nil {
				return nil, "", err
			}
			if _, err = out.Write(data); err != nil {
				return nil, "", err
			}
		default:
			if _, err = io.Copy(out, part); err != nil {
				return nil, "", err
			}
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return rewritten.Bytes(), writer.FormDataContentType(), nil
}

func validateNativeVideoReferences(body []byte, contentType string, verified []string) error {
	counts := make(map[string]int, len(verified))
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if mediaType == "multipart/form-data" {
		reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			if part.FileName() == "" && (part.FormName() == "input_reference" || multipartReferenceVideoField(part.FormName())) {
				data, err := io.ReadAll(part)
				if err != nil {
					return err
				}
				counts[string(data)]++
			}
		}
	} else {
		sources, err := videoReferenceSources(body, "", false)
		if err != nil {
			return err
		}
		for _, source := range sources {
			counts[source.value]++
		}
	}
	for _, url := range verified {
		if counts[url] == 0 {
			return errors.New("the selected native video adapter cannot send this reference field; use the provider's native reference format")
		}
		counts[url]--
	}
	return nil
}

func (s *OpenAIGatewayService) MeasureVideoReferences(ctx context.Context, billing *VideoReferenceBilling, body []byte, contentType string, unified, quoteOnly bool) ([]byte, string, error) {
	if billing == nil || billing.PricePerSecond == 0 {
		return body, contentType, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	meter := referenceVideoMeter{ctx: ctx, uploader: s.mediaResultUploader(), cache: make(map[string]referenceVideoMeasurement), quoteOnly: quoteOnly}
	mediaType, params, _ := mime.ParseMediaType(contentType)
	var err error
	if mediaType == "multipart/form-data" {
		if err := httputil.ReserveRequestBodyMemory(ctx, 3*int64(len(body))); err != nil {
			return nil, "", err
		}
		body, contentType, err = meter.rewriteMultipart(body, params["boundary"], unified)
	} else {
		body, err = meter.rewriteJSON(body, unified)
	}
	if err != nil {
		return nil, "", err
	}
	billing.DurationMilliseconds = meter.duration
	billing.verifiedURLs = meter.verifiedURLs
	return body, contentType, nil
}
