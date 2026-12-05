//go:build unit

package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bodyutil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Opt-in with -bench and -benchtime=1x. One iteration is a burst from one
// API key. A barrier keeps all responses outstanding until every upload has
// reached the loopback upstream or failed. No external account is contacted.
func BenchmarkImageEditBatch200(b *testing.B) {
	for _, tc := range []struct {
		name        string
		sizeKiB     int
		rewrite     bool
		chunked     bool
		hold        time.Duration
		largeOutput bool
	}{
		{name: "Typical", sizeKiB: 3426},
		{name: "LargeRewrite", sizeKiB: 6656, rewrite: true},
		{name: "TypicalChunked", sizeKiB: 3426, rewrite: true, chunked: true},
		{name: "LargeChunked", sizeKiB: 6656, rewrite: true, chunked: true},
		{name: "SlowUpstream", sizeKiB: 3426, rewrite: true, hold: 35 * time.Second},
		{name: "LargeResponse", sizeKiB: 3426, rewrite: true, largeOutput: true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			const clients = 200
			image := bytes.Repeat([]byte{0x42}, tc.sizeKiB<<10)
			digest := sha256.Sum256(image)
			var payload bytes.Buffer
			form := multipart.NewWriter(&payload)
			if !tc.rewrite {
				require.NoError(b, form.WriteField("model", "gpt-image-2"))
			}
			require.NoError(b, form.WriteField("prompt", "Edit batch fixture"))
			part, err := form.CreateFormFile("image", "fixture.png")
			require.NoError(b, err)
			_, err = part.Write(image)
			require.NoError(b, err)
			require.NoError(b, form.Close())
			contentType := form.FormDataContentType()
			output := "aW1hZ2U="
			if tc.largeOutput {
				output = base64.StdEncoding.EncodeToString(image[:1<<20])
			}
			response := []byte(`{"created":1710000000,"data":[{"b64_json":"` + output + `"}]}`)
			var arrivals atomic.Int32
			var barrier atomic.Pointer[chan struct{}]
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reader, err := r.MultipartReader()
				if err == nil {
					err = verifyBatchEdit(reader, digest)
				}
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				arrivals.Add(1)
				<-*barrier.Load()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(response)
			}))
			b.Cleanup(upstream.Close)
			budget := bodyutil.NewBodyMemoryBudget(4190812160)
			gateway := nativeImageGateway(b, upstream, budget)
			b.ResetTimer()
			for range b.N {
				ready := make(chan struct{})
				barrier.Store(&ready)
				arrivals.Store(0)
				var failures atomic.Int32
				var workers sync.WaitGroup
				results := make(chan error, clients)
				times := make([]time.Duration, clients)
				start := make(chan struct{})
				for i := range clients {
					workers.Go(func() {
						<-start
						begin := time.Now()
						ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
						defer cancel()
						req, err := http.NewRequestWithContext(ctx, http.MethodPost, gateway.URL+"/v1/images/edits", bytes.NewReader(payload.Bytes()))
						if err == nil {
							req.Header.Set("Content-Type", contentType)
							if tc.chunked {
								req.ContentLength = -1
							}
							err = batchEditResult(gateway.Client(), req, output)
						}
						if err != nil {
							failures.Add(1)
							results <- err
						}
						times[i] = time.Since(begin)
					})
				}
				begin := time.Now()
				close(start)
				deadline := time.NewTimer(50 * time.Second)
				tick := time.NewTicker(5 * time.Millisecond)
			wait:
				for arrivals.Load()+failures.Load() < clients {
					select {
					case <-deadline.C:
						break wait
					case <-tick.C:
					}
				}
				tick.Stop()
				deadline.Stop()
				overlap := arrivals.Load()
				toUpstream := time.Since(begin)
				if overlap == clients && tc.hold > 0 {
					time.Sleep(tc.hold)
				}
				close(ready)
				workers.Wait()
				close(results)
				sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
				b.Logf("started=%d overlapping=%d errors=%d last_upload=%v p95=%v elapsed=%v", clients, overlap, len(results), toUpstream, times[189], time.Since(begin))
				if err := <-results; err != nil {
					b.Fatal(err)
				}
				require.EqualValues(b, clients, overlap)
			}
		})
	}
}

func verifyBatchEdit(reader *multipart.Reader, digest [sha256.Size]byte) error {
	foundImage, foundModel := false, false
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch part.FormName() {
		case "image":
			h := sha256.New()
			if _, err := io.Copy(h, part); err != nil {
				return err
			}
			foundImage = bytes.Equal(h.Sum(nil), digest[:])
		case "model":
			data, err := io.ReadAll(part)
			if err != nil {
				return err
			}
			foundModel = string(data) == "gpt-image-2"
		}
	}
	if !foundImage || !foundModel {
		return fmt.Errorf("invalid upstream upload: image matched=%v, model matched=%v", foundImage, foundModel)
	}
	return nil
}

func batchEditResult(client *http.Client, req *http.Request, expectedOutput string) error {
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK || gjson.GetBytes(body, "data.0.b64_json").String() != expectedOutput {
		return fmt.Errorf("status %d, response length %d: %.200s", resp.StatusCode, len(body), strings.TrimSpace(string(body)))
	}
	return nil
}
