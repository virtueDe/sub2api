package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// A submission is compiled once, before the async audit. The detached task
// retains the exact bytes sent through the native gateway, without an extra
// copy of any client uploads.
type geminiImageSubmission struct {
	model        string
	count        int
	body         []byte
	native       bool
	extended     bool
	outputPrefix string
	compatAudit  func(bool) []byte
}

const geminiImageSubmissionKey = "gemini_image_submission"

func submittedGeminiImage(c *gin.Context) *geminiImageSubmission {
	value, _ := c.Get(geminiImageSubmissionKey)
	prepared, _ := value.(*geminiImageSubmission)
	return prepared
}

func prepareGeminiImage(c *gin.Context, svc *service.OpenAIGatewayService, body []byte) (*geminiImageSubmission, error) {
	if err := httputil.ReserveImageWorkingMemory(c.Request.Context(), len(body), 8); err != nil {
		return nil, err
	}
	contentType := c.GetHeader("Content-Type")
	if name, duplicate := requestmodel.ConflictingField(contentType, body); duplicate {
		return nil, fmt.Errorf("duplicate field %s", name)
	}
	var fields map[string]json.RawMessage
	isForm := isMultipartImagesContentType(contentType)
	if !isForm {
		if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
			return nil, errors.New("failed to parse request body")
		}
	}
	p := &geminiImageSubmission{count: 1}
	_, p.native = fields["contents"]
	var compat *service.OpenAIImagesRequest
	var err error
	if p.native {
		if err = p.parseNative(fields); err != nil {
			return nil, err
		}
	} else {
		compat, err = svc.ParseGeminiImagesRequest(c, body)
		if err != nil {
			return nil, err
		}
		if compat.Stream && strings.HasSuffix(c.Request.URL.Path, "/async") {
			return nil, errors.New("streaming image requests cannot be submitted as asynchronous tasks")
		}
		if isForm {
			fields, err = geminiFormOptions(contentType, body)
			if err != nil {
				return nil, err
			}
		}
		if raw, ok := fields["n"]; ok && json.Unmarshal(raw, &compat.N) != nil {
			return nil, errors.New("n must be an integer")
		}
		p.model, p.count = compat.Model, compat.N
		if !compat.ExplicitModel {
			p.model = "gemini-2.5-flash-image"
		}
	}
	if p.count < 1 || p.count > 4 {
		return nil, errors.New("n must be between 1 and 4")
	}
	p.model = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(p.model)), "models/")
	if !service.IsGeminiImageGenerationModel(p.model) || !geminiImageModelName.MatchString(p.model) {
		return nil, errors.New("images endpoint requires a Gemini image model")
	}
	p.extended = p.native || p.model == "gemini-nano-banana-3"
	if compat != nil {
		// Keep Images controls out of generateContent. With native contents
		// the entire provider object is preserved, including future extensions.
		dest := make(map[string]json.RawMessage)
		for _, key := range geminiConfigKeys {
			if val, ok := fields[key]; ok {
				dest[key] = val
				p.extended = true
			}
		}
		if fields["aspect_ratio"] != nil && fields["aspectRatio"] != nil {
			return nil, errors.New("use only one of aspect_ratio and aspectRatio")
		}
		for _, name := range []string{"image_size", "imageSize"} {
			if val, ok := fields[name]; ok {
				if compat.ExplicitSize || json.Unmarshal(val, &compat.Size) != nil || compat.Size == "" {
					return nil, errors.New("provide a single non-empty size, imageSize or image_size")
				}
				compat.ExplicitSize = true
			}
		}
		fields = dest
	}
	if err := p.configure(fields, compat); err != nil {
		return nil, err
	}
	if compat != nil {
		task := gjson.GetBytes(fields["generationConfig"], "imageConfig.task").String()
		if compat.Prompt == "" && (task != "UPSCALE" || !compat.HasImageInputs()) {
			return nil, errors.New("prompt is required unless upscaling an input image")
		}
		if err := svc.InlineGeminiImageInputs(c.Request.Context(), compat); err != nil {
			return nil, err
		}
		fields["contents"], err = geminiImageContents(compat)
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(c.Request.URL.Path, "/async") {
			p.compatAudit = compat.ModerationBodyWithImages
		}
	}
	p.body, err = json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	return p, nil
}

var geminiImageModelName = regexp.MustCompile("^[a-z0-9][a-z0-9._-]*$")
var geminiPixelSize = regexp.MustCompile("^[1-9][0-9]*[xX][1-9][0-9]*$")

var geminiConfigKeys = []string{
	"generationConfig", "generation_config", "systemInstruction", "system_instruction",
	"tools", "toolConfig", "tool_config", "safetySettings", "safety_settings", "cachedContent",
	"cached_content", "outputConfig", "output_config", "labels", "serviceTier", "service_tier",
	"modelArmorConfig", "model_armor_config",
}

// The shared multipart parser owns file limits and upload sources. Read only
// the additional Gemini JSON fields, skipping file data without buffering it.
func geminiFormOptions(contentType string, body []byte) (map[string]json.RawMessage, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, err
	}
	fields := make(map[string]json.RawMessage)
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			return fields, nil
		}
		if err != nil {
			return nil, err
		}
		name := part.FormName()
		if part.FileName() != "" || !slices.Contains(geminiConfigKeys, name) {
			continue
		}
		raw, err := io.ReadAll(part)
		if err != nil {
			return nil, err
		}
		_, conflict := requestmodel.ConflictingField("application/json", raw)
		if !json.Valid(raw) || fields[name] != nil || conflict {
			return nil, fmt.Errorf("invalid or duplicate JSON field %s", name)
		}
		fields[name] = raw
	}
}

func (p *geminiImageSubmission) parseNative(fields map[string]json.RawMessage) error {
	if json.Unmarshal(fields["model"], &p.model) != nil || strings.TrimSpace(p.model) == "" {
		return errors.New("model is required with contents")
	}
	if raw, ok := fields["n"]; ok && (json.Unmarshal(raw, &p.count) != nil || p.count < 1 || string(raw) == "null") {
		return errors.New("n must be a positive integer")
	}
	if raw, ok := fields["stream"]; ok && string(raw) != "false" {
		return errors.New("native image requests require stream=false")
	}
	for _, key := range []string{"prompt", "image", "images", "mask", "markup", "size", "aspect_ratio", "aspectRatio", "imageSize", "image_size", "quality", "background", "response_format", "output_format", "output_compression"} {
		if _, ok := fields[key]; ok {
			return fmt.Errorf("%s cannot be combined with contents; use native Gemini fields", key)
		}
	}
	for _, key := range []string{"model", "n", "stream"} {
		delete(fields, key)
	}
	contents := gjson.ParseBytes(fields["contents"])
	if !contents.IsArray() {
		return errors.New("contents must be an array")
	}
	var last gjson.Result
	valid := true
	contents.ForEach(func(_, item gjson.Result) bool {
		last = item
		parts := item.Get("parts")
		valid = parts.IsArray() && len(parts.Array()) > 0
		return valid
	})
	if !valid || !last.Exists() {
		return errors.New("contents must contain non-empty parts")
	}
	if role := last.Get("role"); role.Exists() && (role.Type != gjson.String || role.Str != "user") {
		return errors.New("last contents role must be user")
	}
	usable := false
	last.Get("parts").ForEach(func(_, part gjson.Result) bool {
		for _, key := range []string{"text", "inlineData.data", "inline_data.data", "fileData.fileUri", "file_data.file_uri"} {
			if v := part.Get(key); v.Type == gjson.String && strings.TrimSpace(v.Str) != "" {
				usable = true
				return false
			}
		}
		return true
	})
	if !usable {
		return errors.New("contents must include user text or media")
	}
	return nil
}

// Canonicalize only fields the adapter reads or merges. Preserve all other
// fields and JSON numbers exactly, including explicit zero and false.
func geminiAliases(obj map[string]any, keys ...string) error {
	for i := 0; i < len(keys); i += 2 {
		camel, snake := keys[i], keys[i+1]
		if val, ok := obj[snake]; ok {
			if _, dup := obj[camel]; dup {
				return fmt.Errorf("use only one of %s and %s", camel, snake)
			}
			obj[camel] = val
			delete(obj, snake)
		}
	}
	return nil
}

func geminiObject(obj map[string]any, key string) (map[string]any, error) {
	if value, exists := obj[key]; exists {
		m, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be an object", key)
		}
		return m, nil
	}
	return map[string]any{}, nil
}

func (p *geminiImageSubmission) configure(fields map[string]json.RawMessage, compat *service.OpenAIImagesRequest) error {
	for _, pair := range [][2]string{{"generationConfig", "generation_config"}, {"outputConfig", "output_config"}, {"cachedContent", "cached_content"}, {"systemInstruction", "system_instruction"}, {"safetySettings", "safety_settings"}, {"toolConfig", "tool_config"}} {
		if raw, ok := fields[pair[1]]; ok {
			if _, dup := fields[pair[0]]; dup {
				return fmt.Errorf("use only one of %s and %s", pair[0], pair[1])
			}
			fields[pair[0]] = raw
			delete(fields, pair[1])
		}
	}
	if raw, ok := fields["outputConfig"]; ok {
		var output map[string]any
		if json.Unmarshal(raw, &output) != nil || output == nil {
			return errors.New("outputConfig must be an object")
		}
		if err := geminiAliases(output, "outputUriPrefix", "output_uri_prefix"); err != nil {
			return err
		}
		if val, ok := output["outputUriPrefix"]; ok {
			p.outputPrefix, _ = val.(string)
			if !geminiCloudURI(p.outputPrefix) {
				return errors.New("invalid outputConfig.outputUriPrefix")
			}
		}
	}
	cfg := map[string]any{}
	if raw, ok := fields["generationConfig"]; ok {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if dec.Decode(&cfg) != nil || cfg == nil {
			return errors.New("generationConfig must be an object")
		}
	}
	if err := geminiAliases(cfg, "responseModalities", "response_modalities", "imageConfig", "image_config", "thinkingConfig", "thinking_config"); err != nil {
		return err
	}
	if val, ok := cfg["responseModalities"]; ok {
		list, _ := val.([]any)
		image := false
		for _, v := range list {
			if v == "IMAGE" || v == json.Number("2") {
				image = true
			}
		}
		if !image {
			return errors.New("responseModalities must include IMAGE")
		}
	} else if !p.native {
		cfg["responseModalities"] = []string{"IMAGE"}
	}
	img, err := geminiObject(cfg, "imageConfig")
	if err != nil {
		return err
	}
	if err = geminiAliases(img, "aspectRatio", "aspect_ratio", "imageSize", "image_size", "imageOutputOptions", "image_output_options"); err != nil {
		return err
	}
	if compat != nil {
		if err := p.mergeImageOptions(img, compat); err != nil {
			return err
		}
	}
	if raw, ok := img["imageSize"]; ok {
		size, ok := raw.(string)
		if !ok || strings.TrimSpace(size) == "" || utf8.RuneCountInString(size) > service.ImageSizeMetadataMaxChars {
			return errors.New("invalid imageSize")
		}
		if geminiPixelSize.MatchString(size) && img["aspectRatio"] != nil {
			return errors.New("custom imageSize cannot be combined with aspectRatio")
		}
	}
	if p.model == "gemini-nano-banana-3" {
		opts, err := geminiObject(img, "imageOutputOptions")
		if err != nil {
			return err
		}
		if err := geminiAliases(opts, "mimeType", "mime_type", "compressionQuality", "compression_quality"); err != nil {
			return err
		}
		if img["background"] == "TRANSPARENT" && opts["mimeType"] == "image/jpeg" {
			return errors.New("transparent background cannot use JPEG")
		}
		if img["task"] == "UPSCALE" && img["aspectRatio"] != nil {
			return errors.New("UPSCALE cannot be combined with aspectRatio")
		}
		if img["task"] == "SVG_LAYERING" && (len(gjson.ParseBytes(fields["contents"]).Array()) > 1 || len(gjson.ParseBytes(fields["tools"]).Array()) > 0) {
			return errors.New("SVG_LAYERING requires a single turn without tools")
		}
	}
	if len(img) > 0 {
		cfg["imageConfig"] = img
	}
	if len(cfg) > 0 {
		fields["generationConfig"], err = json.Marshal(cfg)
	}
	return err
}

func geminiCloudURI(value string) bool {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "gs" || u.Hostname() == "" || u.Host != u.Hostname() || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || strings.Contains(u.Path, "\\") {
		return false
	}
	return u.Path == "" || u.Path == "/" || path.Clean(u.Path) == strings.TrimSuffix(u.Path, "/")
}

func mergeGeminiOption(obj map[string]any, key string, value any) error {
	if prev, ok := obj[key]; ok && prev != value {
		return fmt.Errorf("conflicting %s and Images options", key)
	}
	obj[key] = value
	return nil
}

func (p *geminiImageSubmission) mergeImageOptions(img map[string]any, req *service.OpenAIImagesRequest) error {
	size := strings.ToUpper(strings.TrimSpace(req.Size))
	ratio := strings.TrimSpace(req.AspectRatio)
	switch size {
	case "512", "1K", "2K", "4K", "8K":
		if err := mergeGeminiOption(img, "imageSize", size); err != nil {
			return err
		}
	case "", "AUTO":
	default:
		if geminiPixelSize.MatchString(size) && p.model == "gemini-nano-banana-3" {
			if err := mergeGeminiOption(img, "imageSize", strings.ToLower(size)); err != nil {
				return err
			}
		} else if geminiPixelSize.MatchString(size) {
			// Preserve the legacy width x height convention on earlier models.
			ratio = geminiAspectRatio(req)
		} else {
			return errors.New("use an image size tier, WIDTHxHEIGHT, or native imageConfig.imageSize")
		}
	}
	if ratio != "" {
		if err := mergeGeminiOption(img, "aspectRatio", ratio); err != nil {
			return err
		}
	}
	if p.model != "gemini-nano-banana-3" {
		return nil
	}
	if req.Background != "" {
		if err := mergeGeminiOption(img, "background", strings.ToUpper(req.Background)); err != nil {
			return err
		}
	}
	if req.OutputFormat != "" || req.OutputCompression != nil {
		opts, err := geminiObject(img, "imageOutputOptions")
		if err != nil {
			return err
		}
		if err := geminiAliases(opts, "mimeType", "mime_type", "compressionQuality", "compression_quality"); err != nil {
			return err
		}
		if req.OutputFormat != "" {
			format := strings.TrimPrefix(strings.ToLower(req.OutputFormat), "image/")
			if format == "jpg" {
				format = "jpeg"
			}
			if err := mergeGeminiOption(opts, "mimeType", "image/"+format); err != nil {
				return err
			}
		}
		if req.OutputCompression != nil {
			if err := mergeGeminiOption(opts, "compressionQuality", json.Number(strconv.Itoa(*req.OutputCompression))); err != nil {
				return err
			}
		}
		img["imageOutputOptions"] = opts
	}
	return nil
}
