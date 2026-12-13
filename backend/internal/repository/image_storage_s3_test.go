package repository

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestS3GeminiSVGIsAnAttachment(t *testing.T) {
	headers := make(chan http.Header, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	store, err := NewS3ImageStorage(context.Background(), &config.ImageStorageConfig{
		Endpoint: server.URL, Region: "us-east-1", Bucket: "images", ForcePathStyle: true,
		AccessKeyID: "test", SecretAccessKey: "test", PublicBaseURL: "https://files.example.org",
	})
	require.NoError(t, err)
	for _, tc := range []struct{ kind, disposition string }{{"image/svg+xml", "attachment"}, {"image/png", ""}} {
		_, err := store.Save(context.Background(), "sample", tc.kind, []byte("sample"))
		require.NoError(t, err)
		got := <-headers
		require.Equal(t, tc.kind, got.Get("Content-Type"))
		require.Equal(t, tc.disposition, got.Get("Content-Disposition"))
	}
}
