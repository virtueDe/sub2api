package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type fakePrivateResults struct {
	key   string
	data  []byte
	reads int
	err   error
}

func (f *fakePrivateResults) Put(_ context.Context, key string, data []byte) error {
	if f.err != nil {
		return f.err
	}
	f.key, f.data = key, bytes.Clone(data)
	return nil
}

func (f *fakePrivateResults) Open(_ context.Context, key string) (io.ReadCloser, error) {
	f.reads++
	if f.err != nil {
		return nil, f.err
	}
	if key != f.key {
		return nil, errors.New("unexpected object")
	}
	return io.NopCloser(bytes.NewReader(f.data)), nil
}

func largeGeminiResult() json.RawMessage {
	return json.RawMessage(`{"data":[{"b64_json":"` + base64.StdEncoding.EncodeToString(pngBytes) +
		`"}],"gemini":[{"candidates":[{"content":{"parts":[{"text":"first"},{"data_index":0,"thoughtSignature":"` +
		strings.Repeat("x", 1<<20) + `"},{"thought_signature":"second"}]}}]}]}`)
}

func TestImageTaskPrivateResultRoundTrip(t *testing.T) {
	ctx := t.Context()
	owner := ImageTaskOwner{UserID: 11, APIKeyID: 42}
	records, objects := &imageTaskMemoryStore{}, &fakePrivateResults{}
	images := &fakeImageStorage{url: "https://images.test/image.png"}
	s := NewImageTaskServiceWithUploader(records, NewImageResultUploader(images, "", 0, nil), time.Hour, time.Minute)
	s.results = newPrivateTaskResults(objects, 100)
	s.resultTTL = 7 * time.Minute
	task, err := s.Create(ctx, owner)
	require.NoError(t, err)
	result := largeGeminiResult()
	require.NoError(t, s.Complete(ctx, task.ID, http.StatusOK, result))
	require.Len(t, images.saved, 1)
	require.Empty(t, records.task.Result)
	require.NotNil(t, records.task.ResultRef)
	require.Equal(t, s.resultTTL, records.ttl)
	raw, err := json.Marshal(records.task)
	require.NoError(t, err)
	require.Less(t, len(raw), 1024)
	require.NotContains(t, string(raw), "thoughtSignature")
	require.True(t, strings.HasPrefix(objects.key, "image-task-results/v1/"))
	for _, unauthorized := range []ImageTaskOwner{{11, 43}, {12, 42}} {
		_, err = s.Get(ctx, unauthorized, task.ID)
		require.ErrorIs(t, err, ErrImageTaskNotFound)
	}
	require.Zero(t, objects.reads)
	reader := NewImageTaskService(records)
	_, err = reader.Get(ctx, owner, task.ID)
	require.ErrorIs(t, err, ErrImageTaskUnavailable)
	reader.results = newPrivateTaskResults(objects, 0)
	for range 2 {
		got, err := reader.Get(ctx, owner, task.ID)
		require.NoError(t, err)
		require.Equal(t, images.url, got.ImageURL)
		require.False(t, gjson.GetBytes(got.Result, "data.0.b64_json").Exists())
		require.JSONEq(t, gjson.GetBytes(result, "gemini").Raw, gjson.GetBytes(got.Result, "gemini").Raw)
		public, err := json.Marshal(got)
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(public, "result_ref").Exists())
		require.NotContains(t, string(public), objects.key)
	}
	require.Empty(t, records.task.Result)
}

func TestImageTaskPrivateResultSelection(t *testing.T) {
	p := newPrivateTaskResults(&fakePrivateResults{}, 100)
	payload := func(n int) []byte {
		const start = `{"gemini":[{"text":"`
		const end = `"}]}`
		return []byte(start + strings.Repeat("a", n-len(start)-len(end)) + end)
	}
	require.False(t, p.shouldWrite("id", payload(inlineTaskResultLimit)))
	require.True(t, p.shouldWrite("id", payload(inlineTaskResultLimit+1)))
	require.False(t, p.shouldWrite("id", []byte(`{"text":"`+strings.Repeat("a", 1<<20)+`"}`)))
	p.writePercent = 0
	require.False(t, p.shouldWrite("id", largeGeminiResult()))
}

func TestImageTaskPrivateResultErrors(t *testing.T) {
	owner := ImageTaskOwner{UserID: 11, APIKeyID: 42}
	ctx := WithImageUpstreamResponsePassthrough(t.Context(), true)
	records, objects := &imageTaskMemoryStore{}, &fakePrivateResults{}
	s := NewImageTaskService(records)
	s.results = newPrivateTaskResults(objects, 100)
	task, err := s.Create(ctx, owner)
	require.NoError(t, err)
	result := largeGeminiResult()
	objects.err = errors.New("private backend read/write failed")
	failure, err := s.CompleteWithOutcome(ctx, task.ID, 200, result)
	require.NoError(t, err)
	require.NotNil(t, failure)
	require.Equal(t, http.StatusServiceUnavailable, failure.StatusCode)
	require.NotContains(t, string(failure.Error), objects.err.Error())
	require.Equal(t, ImageTaskStatusFailed, records.task.Status)
	require.Empty(t, records.task.Result)
	require.Nil(t, records.task.ResultRef)

	objects.err = nil
	task, err = s.Create(ctx, owner)
	require.NoError(t, err)
	require.NoError(t, s.Complete(ctx, task.ID, 200, result))
	got, err := s.Get(ctx, owner, task.ID)
	require.NoError(t, err)
	require.Equal(t, result, got.Result)
	for _, bad := range [][]byte{nil, result[:len(result)-1], append(bytes.Clone(result), ' '), bytes.Replace(result, []byte("first"), []byte("other"), 1)} {
		objects.data = bad
		_, err := s.Get(ctx, owner, task.ID)
		require.ErrorIs(t, err, ErrImageTaskUnavailable)
	}
	objects.err = context.DeadlineExceeded
	_, err = s.Get(ctx, owner, task.ID)
	require.ErrorIs(t, err, ErrImageTaskUnavailable)
	require.Equal(t, ImageTaskStatusCompleted, records.task.Status)
	objects.err, objects.data = nil, result
	_, err = s.Get(ctx, owner, task.ID)
	require.NoError(t, err)
}
