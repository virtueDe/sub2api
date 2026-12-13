package handler

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestBuildGeminiImageRequestPreservesMIMEParameters(t *testing.T) {
	contentType := `image/png; name="a;base64,b"`
	body, err := geminiImageContents(&service.OpenAIImagesRequest{
		Prompt: "keep", Uploads: []service.OpenAIImagesUpload{{ContentType: contentType, Data: []byte("abc")}},
	})
	require.NoError(t, err)
	require.Equal(t, contentType, gjson.GetBytes(body, "0.parts.1.inlineData.mimeType").String())
	decoded, err := base64.StdEncoding.DecodeString(gjson.GetBytes(body, "0.parts.1.inlineData.data").String())
	require.NoError(t, err)
	require.Equal(t, []byte("abc"), decoded)
}

func TestBuildGeminiImageRequestIgnoresUnsupportedOptions(t *testing.T) {
	req := &service.OpenAIImagesRequest{
		Model:          "gemini-2.5-flash-image",
		Prompt:         "draw a cat",
		Size:           "1536x1024",
		Quality:        "high",
		Background:     "transparent",
		ResponseFormat: "url",
		Uploads: []service.OpenAIImagesUpload{{
			ContentType: "image/png",
			Data:        []byte("png"),
		}},
	}
	rawContents, err := geminiImageContents(req)
	require.NoError(t, err)
	fields := map[string]json.RawMessage{"contents": rawContents}
	prepared := geminiImageSubmission{model: req.Model}
	require.NoError(t, prepared.configure(fields, req))
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got["quality"] != nil || got["background"] != nil || got["response_format"] != nil {
		t.Fatalf("unsupported options leaked into Gemini request: %s", body)
	}
	generationConfig, ok := got["generationConfig"].(map[string]any)
	if !ok {
		t.Fatalf("generationConfig has unexpected type: %T", got["generationConfig"])
	}
	imageConfig, ok := generationConfig["imageConfig"].(map[string]any)
	if !ok {
		t.Fatalf("imageConfig has unexpected type: %T", generationConfig["imageConfig"])
	}
	if aspectRatio := imageConfig["aspectRatio"]; aspectRatio != "3:2" {
		t.Fatalf("aspect ratio = %v, want 3:2", aspectRatio)
	}
	contents, ok := got["contents"].([]any)
	if !ok || len(contents) == 0 {
		t.Fatalf("contents has unexpected value: %#v", got["contents"])
	}
	content, ok := contents[0].(map[string]any)
	if !ok {
		t.Fatalf("first content has unexpected type: %T", contents[0])
	}
	parts, ok := content["parts"].([]any)
	if !ok || len(parts) < 2 {
		t.Fatalf("parts has unexpected value: %#v", content["parts"])
	}
	part, ok := parts[1].(map[string]any)
	if !ok {
		t.Fatalf("second part has unexpected type: %T", parts[1])
	}
	inlineData, ok := part["inlineData"].(map[string]any)
	if !ok {
		t.Fatalf("inlineData has unexpected type: %T", part["inlineData"])
	}
	data := inlineData["data"]
	if data != base64.StdEncoding.EncodeToString([]byte("png")) {
		t.Fatalf("inline data was not encoded: %v", data)
	}
}

func TestGeminiImageItemsFileData(t *testing.T) {
	items, err := geminiImageItems([]byte(`{"candidates":[{"content":{"parts":[{"fileData":{"mimeType":"image/png","fileUri":"https://example.test/a.png"}},{"file_data":{"mime_type":"image/jpeg","file_uri":"https://example.test/b.jpg"}},{"fileData":{"mimeType":"audio/mp3","fileUri":"https://example.test/c.mp3"}}]}}]}`))
	require.NoError(t, err)
	require.Equal(t, []map[string]string{{"url": "https://example.test/a.png"}, {"url": "https://example.test/b.jpg"}}, items)
	for _, uri := range []string{`""`, `123`, `"gs://bucket/image.png"`, `"javascript:alert(1)"`} {
		_, err := geminiImageItems([]byte(`{"candidates":[{"content":{"parts":[{"fileData":{"mimeType":"image/png","fileUri":` + uri + `}}]}}]}`))
		require.Error(t, err)
	}
	items, err = geminiImageItems([]byte(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"aGk="}},{"fileData":{"mimeType":"image/png","fileUri":"gs://bucket/image.png"}}]}}]}`))
	require.ErrorContains(t, err, "public HTTP(S) URL")
	require.Empty(t, items, "must not silently return a partial successful result")
}

func TestGeminiSafetyFailoverKeeps451(t *testing.T) {
	status, message := mapGeminiUpstreamError(451)
	require.Equal(t, 451, status)
	require.Equal(t, "Content blocked by upstream policy", message)
}

func TestNanoBananaImageModelListing(t *testing.T) {
	for _, platform := range []string{service.PlatformGemini, service.PlatformComposite} {
		require.True(t, isImageModelForPlatform(platform, "gemini-nano-banana-2.1"))
	}
}

func TestGeminiImageItemsAcceptsCamelAndSnakeCase(t *testing.T) {
	body := []byte(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"aGk="}},{"inline_data":{"mime_type":"image/jpeg","data":"aGk="}}]}}]}`)
	items, err := geminiImageItems(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0]["b64_json"] != "aGk=" || items[1]["b64_json"] != "aGk=" {
		t.Fatalf("unexpected image items: %#v", items)
	}
}

func geminiImageItems(body []byte) ([]map[string]string, error) {
	items, _, err := collectGeminiImageItems(body, "", false, 0)
	return items, err
}
