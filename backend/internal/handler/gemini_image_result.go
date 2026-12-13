package handler

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/tidwall/gjson"
)

// Keep the candidate and part ordering for follow-up turns. Point to the
// corresponding data[] entry instead of copying media into Redis twice.
func collectGeminiImageItems(body []byte, prefix string, extended bool, offset int) ([]map[string]string, map[string]any, error) {
	var items []map[string]string
	var candidates []map[string]any
	for _, candidate := range gjson.GetBytes(body, "candidates").Array() {
		var parts []map[string]any
		for _, part := range candidate.Get("content.parts").Array() {
			if part.Get("thought").Bool() {
				continue
			}
			item, err := geminiOutputItem(part, prefix, extended)
			if err != nil {
				return nil, nil, err
			}
			var metadata map[string]any
			if extended {
				metadata = geminiResultFields(part, "text", "thoughtSignature", "thought_signature", "imageMetadata", "image_metadata")
			}
			if item != nil {
				if extended {
					metadata["data_index"] = offset + len(items)
				}
				items = append(items, item)
			}
			if len(metadata) > 0 {
				parts = append(parts, metadata)
			}
		}
		if extended {
			entry := geminiResultFields(candidate, "index", "finishReason", "finish_reason", "groundingMetadata", "grounding_metadata", "citationMetadata", "citation_metadata")
			entry["content"] = map[string]any{"role": "model", "parts": parts}
			candidates = append(candidates, entry)
		}
	}
	if len(items) == 0 {
		return nil, nil, errors.New("no output image in Gemini response")
	}
	if !extended {
		return items, nil, nil
	}
	summary := geminiResultFields(gjson.ParseBytes(body), "modelVersion", "model_version", "responseId", "response_id", "usageMetadata", "usage_metadata")
	summary["candidates"] = candidates
	return items, summary, nil
}

func geminiResultFields(source gjson.Result, keys ...string) map[string]any {
	out := make(map[string]any)
	for _, key := range keys {
		if v := source.Get(key); v.Exists() {
			out[key] = json.RawMessage(v.Raw)
		}
	}
	return out
}

func geminiOutputItem(part gjson.Result, prefix string, extended bool) (map[string]string, error) {
	for _, key := range []string{"inlineData", "inline_data", "fileData", "file_data"} {
		media := part.Get(key)
		if !media.IsObject() {
			continue
		}
		kind := media.Get("mimeType").String()
		if kind == "" {
			kind = media.Get("mime_type").String()
		}
		kind = strings.ToLower(strings.TrimSpace(kind))
		inline := key == "inlineData" || key == "inline_data"
		if !strings.HasPrefix(kind, "image/") && (!inline || kind != "") {
			continue
		}
		item := map[string]string{}
		if extended && kind != "" {
			item["mime_type"] = kind
		}
		if inline {
			v := media.Get("data")
			if v.Type != gjson.String || strings.TrimSpace(v.Str) == "" {
				return nil, errors.New("empty inline image")
			}
			item["b64_json"] = strings.TrimSpace(v.Str)
		} else {
			v := media.Get("fileUri")
			if !v.Exists() {
				v = media.Get("file_uri")
			}
			uri := strings.TrimSpace(v.Str)
			u, err := url.Parse(uri)
			switch {
			case err == nil && u.Hostname() != "" && u.User == nil && (u.Scheme == "https" || u.Scheme == "http"):
				item["url"] = uri
			case prefix != "" && geminiCloudURI(uri) && strings.HasPrefix(uri, strings.TrimSuffix(prefix, "/")+"/") && !strings.HasSuffix(uri, "/"):
				item["file_uri"] = uri
			default:
				return nil, errors.New("upstream image file requires a public HTTP(S) URL or the requested Cloud Storage destination")
			}
		}
		return item, nil
	}
	return nil, nil
}
