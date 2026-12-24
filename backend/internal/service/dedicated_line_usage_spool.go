package service

import (
	"bufio"
	"container/heap"
	"context"
	"encoding/gob"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	apperrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
	"github.com/shirou/gopsutil/v4/disk"
)

// Only allowlisted records are spooled. Files are private to this process and
// unlinked immediately where supported, so a crash cannot leave CSV data behind.
func usageTempFile() (*os.File, error) {
	if runtime.GOOS == "windows" {
		// Go forwards FILE_FLAG_DELETE_ON_CLOSE to CreateFile on Windows.
		// The OS closes this handle even if the process exits abnormally.
		const deleteOnClose = 0x04000000
		name := filepath.Join(os.TempDir(), "line-usage-"+uuid.NewString())
		return os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR|deleteOnClose, 0600)
	}
	f, err := os.CreateTemp("", "line-usage-*")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func closeUsageFile(f *os.File) {
	if f == nil {
		return
	}
	if err := f.Close(); err != nil {
		slog.Warn("close line usage spool", "error", err)
	}
}

func checkUsageSpace() error {
	space, err := disk.Usage(os.TempDir())
	if err != nil || space.Free < 1<<30 {
		return apperrors.ServiceUnavailable("LINE_USAGE_STORAGE", "临时目录不可用或剩余空间不足 1 GB，请检查磁盘空间")
	}
	return nil
}

type usageSpool struct {
	file    *os.File
	writer  *bufio.Writer
	encoder *gob.Encoder
	ids     usageIDs
}

func newUsageSpool() (*usageSpool, error) {
	f, err := usageTempFile()
	if err != nil {
		return nil, err
	}
	w := bufio.NewWriterSize(f, 128<<10)
	return &usageSpool{file: f, writer: w, encoder: gob.NewEncoder(w)}, nil
}

func (s *usageSpool) close() {
	closeUsageFile(s.ids.file)
	closeUsageFile(s.file)
}

func (s *usageSpool) add(r LineUsageRecord) error {
	if err := s.ids.add(r.RequestID); err != nil {
		return err
	}
	return s.encoder.Encode(&r)
}

func (s *usageSpool) finish(ctx context.Context) error {
	if err := s.writer.Flush(); err != nil {
		return err
	}
	if err := s.ids.verify(ctx); err != nil {
		return err
	}
	closeUsageFile(s.ids.file)
	s.ids = usageIDs{}
	s.writer, s.encoder = nil, nil
	_, err := s.file.Seek(0, io.SeekStart)
	return err
}

// Each row is decoded once and sent directly to COPY. Check the row count even
// on a clean EOF so a short spool never produces a partially billed batch.
func (data *LineUsageImport) ForEachRecord(ctx context.Context, visit func(LineUsageRecord) error) error {
	decoder := gob.NewDecoder(bufio.NewReaderSize(data.spool.file, 128<<10))
	for i := 0; i < data.Count; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		var row LineUsageRecord
		if err := decoder.Decode(&row); err != nil {
			return err
		}
		if err := visit(row); err != nil {
			return err
		}
		if (i+1)%1000 == 0 {
			data.progress.Store(int64(i + 1))
		}
	}
	if err := decoder.Decode(&LineUsageRecord{}); err != io.EOF {
		return errors.New("unexpected trailing line usage data")
	}
	data.progress.Store(int64(data.Count))
	return nil
}

// Sort small runs of exact IDs, then merge them to detect duplicates even
// across distant chunks. Never retain the CSV rows or a million-entry map.
const usageIDRunSize = 32768

type usageIDs struct {
	ids  []string
	file *os.File
	runs usageRuns
}

func (u *usageIDs) add(id string) error {
	u.ids = append(u.ids, strings.Clone(id))
	if len(u.ids) == usageIDRunSize {
		return u.flush()
	}
	return nil
}

func (u *usageIDs) flush() error {
	if len(u.ids) == 0 {
		return nil
	}
	slices.Sort(u.ids)
	for i := 1; i < len(u.ids); i++ {
		if u.ids[i] == u.ids[i-1] {
			return invalidUsage("CSV 请求 ID 重复")
		}
	}
	if u.file == nil {
		f, err := usageTempFile()
		if err != nil {
			return err
		}
		u.file = f
	}
	start, err := u.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(u.file, 64<<10)
	var size int64
	for _, id := range u.ids {
		// Request IDs are validated to be 1..160 bytes.
		if err := w.WriteByte(byte(len(id))); err != nil {
			return err
		}
		if _, err := w.WriteString(id); err != nil {
			return err
		}
		size += int64(len(id) + 1)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	clear(u.ids)
	u.ids = u.ids[:0]
	u.runs = append(u.runs, &usageRun{reader: bufio.NewReaderSize(io.NewSectionReader(u.file, start, size), 32<<10)})
	return nil
}

type usageRun struct {
	reader *bufio.Reader
	id     string
}

func (r *usageRun) next() error {
	n, err := r.reader.ReadByte()
	if err != nil {
		return err
	}
	if n == 0 || n > 160 {
		return errors.New("invalid usage ID run")
	}
	b, err := r.reader.Peek(int(n))
	if err != nil {
		return io.ErrUnexpectedEOF
	}
	r.id = string(b)
	_, err = r.reader.Discard(int(n))
	return err
}

type usageRuns []*usageRun

func (h usageRuns) Len() int           { return len(h) }
func (h usageRuns) Less(i, j int) bool { return h[i].id < h[j].id }
func (h usageRuns) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *usageRuns) Push(x any) {
	run, ok := x.(*usageRun)
	if !ok {
		panic("usageRuns: invalid element type")
	}
	*h = append(*h, run)
}

func (h *usageRuns) Pop() any {
	old := *h
	last := old[len(old)-1]
	*h = old[:len(old)-1]
	return last
}

func (u *usageIDs) verify(ctx context.Context) error {
	if err := u.flush(); err != nil {
		return err
	}
	if len(u.runs) < 2 {
		return nil
	}
	for _, r := range u.runs {
		if err := r.next(); err != nil {
			return err
		}
	}
	heap.Init(&u.runs)
	var prev string
	for len(u.runs) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		first := u.runs[0]
		if first.id == prev {
			return invalidUsage("CSV 请求 ID 重复")
		}
		prev = first.id
		if err := first.next(); err == io.EOF {
			heap.Pop(&u.runs)
		} else if err != nil {
			return err
		} else {
			heap.Fix(&u.runs, 0)
		}
	}
	return nil
}
