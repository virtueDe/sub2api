package service

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"reflect"
	"strings"
)

// VideoTaskParameters is JSON text so JSONB and the browser preserve upstream
// number literals, such as 64-bit seeds, without rounding or rejecting them.
type VideoTaskParameters string

func captureVideoTaskParameters(req *http.Request, body []byte) VideoTaskParameters {
	parameters := struct {
		Query url.Values `json:"query,omitempty"`
		Body  any        `json:"body,omitempty"`
	}{Query: make(url.Values)}
	for name, values := range req.URL.Query() {
		for _, value := range values {
			if text, ok := filterVideoTaskTextParameter(name, value); ok {
				parameters.Query[name] = append(parameters.Query[name], text)
			}
		}
	}
	mediaType, params, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if mediaType == "multipart/form-data" {
		parameters.Body = captureVideoTaskForm(multipart.NewReader(bytes.NewReader(body), params["boundary"]))
	} else if value, ok := decodeVideoTaskJSON(body); ok {
		parameters.Body, _ = filterVideoTaskParameter("", value, false)
	}
	if len(parameters.Query) == 0 && parameters.Body == nil {
		return ""
	}
	encoded, _ := json.MarshalIndent(parameters, "", "  ")
	return VideoTaskParameters(encoded)
}

func decodeVideoTaskJSON(body []byte) (any, bool) {
	if !json.Valid(body) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	err := decoder.Decode(&value)
	return value, err == nil
}

func captureVideoTaskForm(reader *multipart.Reader) url.Values {
	fields := make(url.Values)
	for {
		part, err := reader.NextPart()
		if err != nil {
			return fields
		}
		name := videoTaskFormField(part)
		if name == "" {
			continue
		}
		raw, err := io.ReadAll(part)
		if err != nil {
			return fields
		}
		if text, ok := filterVideoTaskTextParameter(name, string(raw)); ok {
			fields[name] = append(fields[name], text)
		}
	}
}

func filterVideoTaskTextParameter(name, value string) (string, bool) {
	if trimmed := strings.TrimSpace(value); len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		if decoded, ok := decodeVideoTaskJSON([]byte(trimmed)); ok {
			filtered, keep := filterVideoTaskParameter(name, decoded, false)
			if !keep {
				return "", false
			}
			if reflect.DeepEqual(decoded, filtered) {
				return value, true
			}
			sanitized, err := json.Marshal(filtered)
			return string(sanitized), err == nil
		}
	}
	filtered, _ := filterVideoTaskParameter(name, value, false)
	text, ok := filtered.(string)
	return text, ok
}

func videoTaskFormField(part *multipart.Part) string {
	_, disposition, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	_, hasFilename := disposition["filename"]
	contentType, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
	if hasFilename || contentType == "application/octet-stream" ||
		strings.HasPrefix(contentType, "image/") || strings.HasPrefix(contentType, "audio/") || strings.HasPrefix(contentType, "video/") {
		return ""
	}
	return part.FormName()
}

func videoTaskParameterName(field string) string {
	if bracket := strings.IndexByte(field, '['); bracket >= 0 {
		field = field[:bracket]
	}
	return strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(field, "_", ""), "-", ""))
}

func isVideoTaskMediaField(field string) bool {
	name := videoTaskParameterName(field)
	switch name {
	case "url", "file", "files", "media", "mediaurl", "reference", "references", "referenceurls", "inputreference",
		"image", "images", "imagelist", "imagetail", "imageurltail", "imagefile", "imgurl", "inputimage", "referenceimage", "referenceimages",
		"video", "videos", "videolist", "videofile", "inputvideo", "referencevideo", "referencevideos",
		"audio", "audiolist", "audiofile", "referenceaudio", "firstframe", "lastframe", "endframe", "mask",
		"firstframeimage", "lastframeimage", "startframeimage", "endframeimage", "tailimage":
		return true
	}
	name = strings.TrimSuffix(name, "s")
	return strings.HasSuffix(name, "imageurl") || strings.HasSuffix(name, "videourl") ||
		strings.HasSuffix(name, "audiourl") || strings.HasSuffix(name, "frameurl")
}

func filterVideoTaskParameter(field string, value any, inMedia bool) (any, bool) {
	name := videoTaskParameterName(field)
	switch name {
	case "authorization", "apikey", "apitoken", "accesstoken", "clientsecret", "password",
		"b64json", "inlinedata", "filedata", "filebytes", "filename":
		return nil, false
	case "data", "base64", "bytes", "buffer", "content", "path":
		if inMedia {
			return nil, false
		}
	}
	isMedia := isVideoTaskMediaField(field)
	switch typed := value.(type) {
	case map[string]any:
		filtered := make(map[string]any, len(typed))
		for key, item := range typed {
			if kept, ok := filterVideoTaskParameter(key, item, inMedia || isMedia); ok {
				filtered[key] = kept
			}
		}
		return filtered, true
	case []any:
		filtered := make([]any, 0, len(typed))
		for _, item := range typed {
			if kept, ok := filterVideoTaskParameter(field, item, inMedia); ok {
				filtered = append(filtered, kept)
			}
		}
		return filtered, true
	case string:
		if isMedia {
			if !isVideoTaskReferenceURL(typed) {
				return nil, false
			}
			return typed, true
		}
		if strings.Contains(strings.ToLower(typed), "data:") {
			typed = videoTaskInlineMedia.ReplaceAllString(typed, "[MEDIA_DATA_OMITTED]")
		}
		return typed, true
	default:
		return value, !isMedia
	}
}

func isVideoTaskReferenceURL(value string) bool {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "http", "https", "asset", "extend":
		return true
	}
	return false
}
