package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	apperrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

const (
	usageUploading = "uploading"
	usageReady     = "ready"
	usageQueued    = "queued"
	usageWriting   = "writing"
	usageDone      = "done"
	usageFailed    = "failed"
	usageTTL       = 30 * time.Minute
)

var errUsageBusy = apperrors.TooManyRequests("LINE_USAGE_BUSY", "专线导入繁忙，请稍后重试或关闭不再使用的预览")

type LineUsageStatus struct {
	UploadID  string          `json:"upload_id"`
	State     string          `json:"state"`
	Processed int64           `json:"processed"`
	Batch     *LineUsageBatch `json:"batch,omitempty"`
}

type usageBinding struct {
	admin, user, line, revision int64
	start, end, key             string
}

func bindingForUsage(in LineUsageUpload, l *DedicatedLine) usageBinding {
	return usageBinding{in.AdminID, in.UserID, l.ID, l.Revision, in.Start, in.End, l.KeyDigest}
}

// All session state is local. No request or database connection stays open
// between chunks, during human review, or while waiting for the writer.
type lineUsageJob struct {
	binding       usageBinding
	parser        *usageCSV
	data          *LineUsageImport
	hash          hash.Hash
	offset, total int64
	expires       time.Time
	status        LineUsageStatus
	err           error
	done          chan struct{}
}

type lineUsageJobs struct {
	ctx     context.Context
	mu      sync.Mutex
	items   map[string]*lineUsageJob
	writer  chan struct{}
	workers sync.WaitGroup
	stopped bool
	parsing bool
}

func (jobs *lineUsageJobs) expireLocked(now time.Time) {
	for id, j := range jobs.items {
		if !j.expires.IsZero() && !now.Before(j.expires) {
			if j.data != nil {
				j.data.spool.close()
			}
			delete(jobs.items, id)
		}
	}
}

func (jobs *lineUsageJobs) stop() {
	jobs.mu.Lock()
	jobs.stopped = true
	jobs.mu.Unlock()
	jobs.workers.Wait()
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	for _, j := range jobs.items {
		if j.data != nil {
			j.data.spool.close()
		}
	}
	jobs.items = nil
}

func (s *DedicatedLineService) usageLine(ctx context.Context, in LineUsageUpload) (*DedicatedLine, error) {
	l, err := s.repo.Get(ctx, in.LineID)
	if err != nil {
		return nil, err
	}
	if l == nil || l.UserID != in.UserID || !l.Enabled {
		return nil, ErrLineUnavailable
	}
	if l.Revision != in.Revision || in.AdminID <= 0 {
		return nil, ErrLineChanged
	}
	return l, nil
}

func (s *DedicatedLineService) beginChunk(in LineUsageUpload) (*lineUsageJob, error) {
	jobs := &s.usage
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	if jobs.stopped || jobs.parsing {
		return nil, errUsageBusy
	}
	jobs.expireLocked(time.Now())
	if jobs.items == nil {
		jobs.items = make(map[string]*lineUsageJob)
		jobs.writer = make(chan struct{}, 1)
	}
	var j *lineUsageJob
	if in.UploadID == "" {
		if in.Offset != 0 {
			return nil, errUsagePreview
		}
		active := 0
		for _, other := range jobs.items {
			if other.data != nil {
				active++
			}
		}
		if active >= 4 {
			return nil, errUsageBusy
		}
		id := uuid.NewString()
		j = &lineUsageJob{total: in.TotalBytes, hash: sha256.New(), status: LineUsageStatus{UploadID: id, State: usageUploading}, done: make(chan struct{})}
		jobs.items[id] = j
	} else {
		j = jobs.items[in.UploadID]
		if j == nil || j.status.State != usageUploading || j.binding.admin != in.AdminID || j.binding.user != in.UserID ||
			j.binding.line != in.LineID || j.binding.revision != in.Revision || j.binding.start != in.Start || j.binding.end != in.End ||
			j.total != in.TotalBytes || j.offset != in.Offset {
			return nil, errUsagePreview
		}
	}
	j.expires = time.Time{}
	jobs.parsing = true
	jobs.workers.Add(1)
	return j, nil
}

func (s *DedicatedLineService) PreviewUsage(ctx context.Context, in LineUsageUpload) (*LineUsageImport, error) {
	size := int64(len(in.File))
	if in.TotalBytes == 0 && in.UploadID == "" {
		in.TotalBytes = size
	}
	if size <= 0 || in.Offset < 0 || in.TotalBytes <= in.Offset || size > in.TotalBytes-in.Offset {
		return nil, invalidUsage("CSV 文件为空或分片顺序错误")
	}
	j, err := s.beginChunk(in)
	if err != nil {
		return nil, err
	}
	jobs := &s.usage
	ok, last := false, in.Offset+size == in.TotalBytes
	defer func() {
		jobs.mu.Lock()
		defer jobs.mu.Unlock()
		defer jobs.workers.Done()
		jobs.parsing = false
		if !ok {
			if j.data != nil {
				j.data.spool.close()
			}
			delete(jobs.items, j.status.UploadID)
		} else if last {
			j.status.State = usageReady
			j.parser = nil
			j.expires = time.Now().Add(usageTTL)
		} else {
			j.expires = time.Now().Add(5 * time.Minute)
		}
	}()
	if err = checkUsageSpace(); err != nil {
		return nil, err
	}
	if j.parser == nil {
		l, err := s.usageLine(ctx, in)
		if err != nil {
			return nil, err
		}
		j.binding = bindingForUsage(in, l)
		j.parser, err = newUsageCSV(in, l)
		if err != nil {
			return nil, err
		}
		j.data = j.parser.data
		j.data.UploadID = j.status.UploadID
	}
	_, _ = j.hash.Write(in.File)
	if err = j.parser.feed(ctx, in.File, last); err != nil {
		return nil, err
	}
	j.offset += size
	if !last {
		ok = true
		return &LineUsageImport{UploadID: j.status.UploadID, LineUsageBatch: LineUsageBatch{Count: j.data.Count}}, nil
	}
	if err = j.parser.finish(ctx); err != nil {
		return nil, err
	}
	l, err := s.usageLine(ctx, in)
	if err != nil {
		return nil, err
	}
	if j.binding != bindingForUsage(in, l) {
		return nil, errUsagePreview
	}
	data := j.data
	if len(data.BillingPeriods) > 0 {
		starts := make([]time.Time, len(data.BillingPeriods))
		for i, p := range data.BillingPeriods {
			starts[i] = p.Start
		}
		paid, err := s.repo.HasPaidRecordPeriods(ctx, l, starts)
		if err != nil {
			return nil, err
		}
		if paid {
			return nil, ErrLineBillSettled
		}
	}
	snapshot, err := json.Marshal(data.BillingPeriods)
	if err != nil {
		return nil, err
	}
	// The sealed receipt identifies this exact immutable preview. The session
	// also checks its owner, revision and key before releasing any status.
	data.PreviewToken, err = s.crypt.Encrypt(fmt.Sprintf("%d|%s|%x|%x", time.Now().Add(usageTTL).Unix(), data.UploadID, j.hash.Sum(nil), sha256.Sum256(snapshot)))
	if err != nil {
		return nil, err
	}
	ok = true
	return data, nil
}

func (s *DedicatedLineService) startUsage(ctx context.Context, in LineUsageUpload) (*lineUsageJob, error) {
	if in.PreviewToken == "" || len(in.PreviewToken) > 1024 {
		return nil, errUsagePreview
	}
	plain, err := s.crypt.Decrypt(in.PreviewToken)
	if err != nil {
		return nil, errUsagePreview
	}
	fields := strings.Split(plain, "|")
	if len(fields) != 4 {
		return nil, errUsagePreview
	}
	exp, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || exp <= time.Now().Unix() {
		return nil, errUsagePreview
	}
	l, err := s.usageLine(ctx, in)
	if err != nil {
		return nil, err
	}
	if len(in.File) > 0 && fmt.Sprintf("%x", sha256.Sum256(in.File)) != fields[2] {
		return nil, errUsagePreview
	}
	jobs := &s.usage
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	j := jobs.items[fields[1]]
	if jobs.stopped || j == nil || j.status.State == usageUploading || j.binding != bindingForUsage(in, l) {
		return nil, errUsagePreview
	}
	if j.status.State != usageReady {
		return nil, ErrLineUsageDuplicate
	}
	if j.data.PreviewToken != in.PreviewToken || !time.Now().Before(j.expires) {
		return nil, errUsagePreview
	}
	j.expires = time.Time{}
	j.status.State = usageQueued
	jobs.workers.Add(1)
	go s.writeUsage(j, l)
	return j, nil
}

func (s *DedicatedLineService) writeUsage(j *lineUsageJob, l *DedicatedLine) {
	jobs := &s.usage
	defer jobs.workers.Done()
	ctx := jobs.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	var batch *LineUsageBatch
	var err error
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("dedicated line import worker panicked", "line_id", l.ID)
			err = apperrors.ServiceUnavailable("LINE_USAGE_FAILED", "专线导入异常，请检查批次后重试")
		}
		j.data.spool.close()
		jobs.mu.Lock()
		defer jobs.mu.Unlock()
		j.status.Processed = j.data.progress.Load()
		j.data = nil
		j.hash = nil
		j.err = err
		j.status.State = usageFailed
		if err == nil {
			j.status.State = usageDone
			j.status.Batch = batch
			slog.Info("dedicated line usage published", "upload_id", j.status.UploadID, "admin_id", j.binding.admin, "line_id", l.ID, "batch_id", batch.ID, "count", batch.Count)
		} else {
			slog.Warn("dedicated line usage import failed", "upload_id", j.status.UploadID, "admin_id", j.binding.admin, "line_id", l.ID, "processed", j.status.Processed)
		}
		j.expires = time.Now().Add(usageTTL)
		close(j.done)
	}()
	select {
	case jobs.writer <- struct{}{}:
		defer func() { <-jobs.writer }()
	case <-ctx.Done():
		err = ctx.Err()
		return
	}
	jobs.mu.Lock()
	j.status.State = usageWriting
	jobs.mu.Unlock()
	batch, err = s.repo.PublishUsage(ctx, l, j.binding.admin, j.data)
}

// ImportUsage is the synchronous service entry point. The HTTP endpoint uses
// StartUsageImport and polls the same worker without holding a long request.
func (s *DedicatedLineService) ImportUsage(ctx context.Context, in LineUsageUpload) (*LineUsageBatch, error) {
	j, err := s.startUsage(ctx, in)
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-j.done:
		return j.status.Batch, j.err
	}
}

func (s *DedicatedLineService) StartUsageImport(ctx context.Context, in LineUsageUpload) (*LineUsageStatus, error) {
	j, err := s.startUsage(ctx, in)
	if err != nil {
		return nil, err
	}
	return &LineUsageStatus{UploadID: j.status.UploadID, State: usageQueued}, nil
}

func (s *DedicatedLineService) UsageImportStatus(admin, user int64, id string) (*LineUsageStatus, error) {
	jobs := &s.usage
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	jobs.expireLocked(time.Now())
	j := jobs.items[id]
	if j == nil || j.status.State == usageUploading || j.binding.admin != admin || j.binding.user != user {
		return nil, errUsagePreview
	}
	if j.err != nil {
		return nil, j.err
	}
	status := j.status
	if j.data != nil {
		status.Processed = j.data.progress.Load()
	}
	return &status, nil
}

func (s *DedicatedLineService) DiscardUsagePreview(admin, user int64, id string) error {
	jobs := &s.usage
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	j := jobs.items[id]
	if j == nil {
		return nil
	}
	if j.expires.IsZero() || j.binding.admin != admin || j.binding.user != user || j.data == nil {
		return errUsagePreview
	}
	j.data.spool.close()
	delete(jobs.items, id)
	return nil
}
