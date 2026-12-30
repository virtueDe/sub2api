package repository

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// Exercise the S3 client and real Redis CAS script using local test servers.
// The slower writer must not change the object already referenced by Redis.
func TestImageTaskPrivateResultConcurrentPublish(t *testing.T) {
	ctx, cancel := context.WithTimeout(service.WithImageUpstreamResponsePassthrough(t.Context(), true), 15*time.Second)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	var objects sync.Map
	entered, release := make(chan struct{}, 1), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/private/image-task-results/v1/") || r.Header.Get("Authorization") == "" {
			http.Error(w, "expected signed private object request", 400)
			return
		}
		switch r.Method {
		case http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil || r.Header.Get("Content-Type") != "application/json" {
				http.Error(w, "bad upload", 400)
				return
			}
			if bytes.Contains(body, []byte("slow")) {
				entered <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return
				}
			}
			objects.Store(r.URL.Path, body)
		case http.MethodGet:
			data, ok := objects.Load(r.URL.Path)
			if !ok {
				http.NotFound(w, r)
				return
			}
			body, ok := data.([]byte)
			if !ok {
				http.Error(w, "invalid test object", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(body)
		default:
			http.Error(w, "unexpected operation", 400)
		}
	}))
	defer server.Close()
	defer cancel()
	client, err := newS3Client(ctx, s3ClientParams{Endpoint: server.URL, ForcePathStyle: true, Region: "us-east-1", AccessKeyID: "test", SecretAccessKey: "test"})
	require.NoError(t, err)
	blob := &privateImageTaskResults{client: client, bucket: "private"}
	cfg := &config.Config{ImageTaskResultTTLSeconds: 600}
	cfg.ImageTaskResults.WritePercent = 100
	s := service.ProvideImageTaskService(NewImageTaskStore(rdb), nil, cfg, blob)
	owner := service.ImageTaskOwner{UserID: 7, APIKeyID: 9}
	// A processing record created by the old version must still pass bytewise CAS.
	const id = "imgtask_legacy"
	key := imageTaskKey(id)
	require.NoError(t, mr.Set(key, `{"id":"imgtask_legacy","user_id":7,"api_key_id":9,"status":"processing","created_at":1,"expires_at":2}`))
	mr.SetTTL(key, time.Hour)
	// Existing inline results are readable without a private object or a rewrite.
	const legacyID = "imgtask_inline"
	require.NoError(t, mr.Set(imageTaskKey(legacyID), `{"id":"imgtask_inline","user_id":7,"api_key_id":9,"status":"completed","result":{"data":[{"url":"https://images.test/old.png"}]}}`))
	legacy, err := s.Get(ctx, owner, legacyID)
	require.NoError(t, err)
	require.Equal(t, "https://images.test/old.png", legacy.ImageURL)
	result := func(label string) []byte {
		return []byte(`{"data":[{"url":"https://image.test/"}],"gemini":[{"thoughtSignature":"` + label + strings.Repeat("x", 1<<20) + `"}]}`)
	}
	done := make(chan error, 1)
	go func() { done <- s.Complete(ctx, id, 200, result("slow")) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("upload did not reach private storage: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	winner := result("winner")
	require.NoError(t, s.Complete(ctx, id, 200, winner))
	close(release)
	require.NoError(t, <-done)
	record, err := mr.Get(key)
	require.NoError(t, err)
	require.Less(t, len(record), 1024)
	require.Contains(t, record, "result_ref")
	require.Equal(t, 10*time.Minute, mr.TTL(key))
	cfg.ImageTaskResults.WritePercent = 0
	reader := service.ProvideImageTaskService(NewImageTaskStore(rdb), nil, cfg, blob)
	got, err := reader.Get(ctx, owner, id)
	require.NoError(t, err)
	require.True(t, bytes.Equal(winner, got.Result))
	t.Logf("full JSON %d bytes, Redis record %d bytes", len(winner), len(record))
	mr.FastForward(11 * time.Minute)
	_, err = reader.Get(ctx, owner, id)
	require.ErrorIs(t, err, service.ErrImageTaskNotFound)
}
