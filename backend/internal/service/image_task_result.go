package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/tidwall/gjson"
)

const (
	inlineTaskResultLimit = 256 << 10
	maxPrivateTaskResult  = 512 << 20
)

// ImageTaskResultStore is private, independent of image URLs and their shorter
// lifetimes. Bucket lifecycle must outlive the Redis result TTL. It also
// removes unreferenced writes after a lost or indeterminate Redis CAS.
type ImageTaskResultStore interface {
	Put(ctx context.Context, key string, data []byte) error
	Open(ctx context.Context, key string) (io.ReadCloser, error)
}

type imageTaskResultRef struct {
	Version int    `json:"version"`
	SHA256  string `json:"sha256"`
	Size    int    `json:"size"`
}

type privateTaskResults struct {
	store        ImageTaskResultStore
	writePercent int
	reads        chan struct{}
	writes       chan struct{}
}

func newPrivateTaskResults(store ImageTaskResultStore, percent int) *privateTaskResults {
	return &privateTaskResults{store: store, writePercent: percent, reads: make(chan struct{}, 4), writes: make(chan struct{}, 4)}
}

func (p *privateTaskResults) shouldWrite(id string, data []byte) bool {
	if p == nil || p.writePercent == 0 || len(data) <= inlineTaskResultLimit {
		return false
	}
	// Only the extended Gemini image response carries the ordered candidates
	// and signatures. Keep other providers' passthrough behavior unchanged.
	bucket := sha256.Sum256([]byte(id))
	return int(binary.BigEndian.Uint32(bucket[:4])%100) < p.writePercent && gjson.GetBytes(data, "gemini.#").Int() > 0
}

// A racing worker with different output can never overwrite the winner.
// Rebuild the owner-bound key on read instead of using a path supplied by Redis.
func privateResultKey(task *ImageTaskRecord, digest string) string {
	owner := sha256.Sum256([]byte(fmt.Sprintf("%d/%d/%s", task.UserID, task.APIKeyID, task.ID)))
	return fmt.Sprintf("image-task-results/v1/%x/%s.json", owner, digest)
}

func (p *privateTaskResults) write(ctx context.Context, task *ImageTaskRecord, data []byte) (*imageTaskResultRef, error) {
	if len(data) > maxPrivateTaskResult {
		return nil, errors.New("private image task result exceeds size limit")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	select {
	case p.writes <- struct{}{}:
		defer func() { <-p.writes }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	digest := sha256.Sum256(data)
	ref := &imageTaskResultRef{Version: 1, SHA256: hex.EncodeToString(digest[:]), Size: len(data)}
	if err := p.store.Put(ctx, privateResultKey(task, ref.SHA256), data); err != nil {
		return nil, err
	}
	return ref, nil
}

func (p *privateTaskResults) read(ctx context.Context, task *ImageTaskRecord) ([]byte, error) {
	if p == nil {
		return nil, errors.New("private image task result storage is not configured")
	}
	ref := task.ResultRef
	if task.Status != ImageTaskStatusCompleted || len(task.Result) != 0 || ref.Version != 1 ||
		ref.Size <= 0 || ref.Size > maxPrivateTaskResult || len(ref.SHA256) != sha256.Size*2 {
		return nil, errors.New("invalid private image task result reference")
	}
	if _, err := hex.DecodeString(ref.SHA256); err != nil {
		return nil, errors.New("invalid private image task result digest")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	select {
	case p.reads <- struct{}{}:
		defer func() { <-p.reads }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	body, err := p.store.Open(ctx, privateResultKey(task, ref.SHA256))
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	// One extra byte detects trailing data without an unbounded read.
	data := make([]byte, ref.Size+1)
	n, err := io.ReadFull(body, data)
	if n != ref.Size || !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, errors.New("invalid private image task result length")
	}
	data = data[:n]
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != ref.SHA256 || !json.Valid(data) {
		return nil, errors.New("invalid private image task result content")
	}
	return data, nil
}
