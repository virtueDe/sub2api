//go:build unit

package handler

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiAsyncExamples(t *testing.T) {
	root := filepath.Join("testdata", "gemini-async")
	paths, err := filepath.Glob(filepath.Join(root, "*.json"))
	require.NoError(t, err)
	require.Len(t, paths, 9)
	for _, file := range paths {
		t.Run(filepath.Base(file), func(t *testing.T) {
			data, err := os.ReadFile(file)
			require.NoError(t, err)
			request := strings.NewReplacer("<source-png-base64>", bananaPNG, "<binary-mask-png-base64>", bananaPNG, "<original-signature>", "testSignature").Replace(string(data))
			f := newGeminiAsyncFixture(t)
			path := bananaEndpoint
			if strings.HasPrefix(filepath.Base(file), "06-") {
				path = "/v1/images/edits/async"
			}
			result := f.run(t, path, request)
			require.Equal(t, "completed", gjson.Get(result, "status").String(), result)
			var want map[string]any
			require.NoError(t, json.Unmarshal([]byte(request), &want))
			delete(want, "model")
			if prompt, ok := want["prompt"]; ok {
				delete(want, "prompt")
				want["contents"] = []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": prompt}}}}
				if _, ok := want["size"]; ok {
					delete(want, "size")
					delete(want, "aspect_ratio")
					want["generationConfig"] = map[string]any{"imageConfig": map[string]any{"imageSize": "8K", "aspectRatio": "1:1"}}
				}
				want["generationConfig"].(map[string]any)["responseModalities"] = []string{"IMAGE"}
			}
			expected, err := json.Marshal(want)
			require.NoError(t, err)
			compare := string(expected)
			if strings.Contains(request, "thoughtSignature") {
				_, _, audits := f.engine.snapshot()
				require.JSONEq(t, compare, string(audits[0].Body))
				compare = nativeHistoryControl(t, compare)
			}
			f.assertWire(t, bananaModel, compare, 1)
		})
	}
}
