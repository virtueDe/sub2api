package service

import (
	"bytes"
	"container/heap"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	apperrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	LineUsageChunkBytes = 4 << 20
	lineUsageSample     = 200
	maxUsageRecordBytes = 1 << 20 // bound malformed, unterminated quoted records across chunks
)

var (
	ErrLineUsageDuplicate = apperrors.Conflict("LINE_USAGE_DUPLICATE", "存在已导入的请求 ID，请核对导出范围，本次未导入任何记录")
	ErrLineUsageMissing   = apperrors.NotFound("LINE_USAGE_NOT_FOUND", "未找到对应的专线使用记录")
	errUsagePreview       = apperrors.Conflict("LINE_USAGE_PREVIEW", "预览已失效或导入内容有变化，请重新预览")
	lineUsagePrivate      = regexp.MustCompile(`(?i)费用|单价|成本|价格|倍率|折扣|金额|计费|扣费|余额|[$¥￥]|\b(?:cost|price|fee|usd|cny|billing)\b|sk-[a-z0-9_-]{8,}`)
)

type LineUsageRepository interface {
	HasPaidRecordPeriods(context.Context, *DedicatedLine, []time.Time) (bool, error)
	PublishUsage(context.Context, *DedicatedLine, int64, *LineUsageImport) (*LineUsageBatch, error)
	AdminUsageDates(context.Context, int64, int64, int64) ([]string, error)
	UsageBatches(context.Context, int64) ([]LineUsageBatch, error)
	UsageRecords(context.Context, int64, int64, int, int) ([]LineUsageRecord, int64, error)
}

// This is the complete allowlist for both preview and publication. Never store
// arbitrary source columns, even in a preview, audit payload or error message.
type LineUsageRecord struct {
	UsedAt       string `json:"used_at"`
	Type         string `json:"type"`
	Group        string `json:"group"`
	Model        string `json:"model"`
	Stream       bool   `json:"stream"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	CacheRead    int64  `json:"cache_read"`
	CacheWrite   int64  `json:"cache_write"`
	Duration     string `json:"duration"`
	IP           string `json:"ip"`
	RequestID    string `json:"request_id"`
	Details      string `json:"details"`
}

type LineUsageBatch struct {
	ID         int64      `json:"id,omitempty"`
	LineID     int64      `json:"line_id,omitempty"`
	LineName   string     `json:"line_name,omitempty"`
	TokenName  string     `json:"token_name"`
	Start      string     `json:"start"`
	End        string     `json:"end"`
	Count      int        `json:"count"`
	ImportedAt *time.Time `json:"imported_at,omitempty"`
}

type LineUsageImport struct {
	UploadID    string `json:"upload_id"`
	ActualStart string `json:"actual_start,omitempty"`
	ActualEnd   string `json:"actual_end,omitempty"`
	spool       *usageSpool
	progress    atomic.Int64
	LineUsageBatch
	BillingPeriods []LineRecordPeriod `json:"billing_periods,omitempty"`
	Records        []LineUsageRecord  `json:"records"`
	PreviewToken   string             `json:"preview_token,omitempty"`
}

type LineUsageUpload struct {
	AdminID, UserID, LineID, Revision int64
	Start, End, PreviewToken          string
	UploadID                          string
	Offset, TotalBytes                int64
	File                              []byte
}

func invalidUsage(message string) error {
	return apperrors.BadRequest("LINE_USAGE_INVALID", message)
}

type usageCSV struct {
	start, end time.Time
	columns    map[string]int
	pending    []byte
	charges    *usageCharges
	data       *LineUsageImport
}

func newUsageCSV(in LineUsageUpload, l *DedicatedLine) (*usageCSV, error) {
	start, err1 := time.Parse(time.DateTime, in.Start)
	end, err2 := time.Parse(time.DateTime, in.End)
	if err1 != nil || err2 != nil || end.Before(start) || start.Year() < 1 || len(in.Start) != 19 || len(in.End) != 19 {
		return nil, invalidUsage("请检查记录的起止时间")
	}

	spool, err := newUsageSpool()
	if err != nil {
		return nil, err
	}
	p := &usageCSV{start: start, end: end, data: &LineUsageImport{LineUsageBatch: LineUsageBatch{Start: in.Start, End: in.End}, spool: spool}}
	if l.BillsFromRecords() {
		p.charges = newUsageCharges(l)
	}
	return p, nil
}

func (p *usageCSV) readHeader(reader *csv.Reader) error {
	header, err := reader.Read()
	if err != nil || len(header) > 64 {
		return invalidUsage("无法读取 CSV 表头，请使用专线导出的原始文件")
	}
	columns := make(map[string]int, len(header))
	for i, name := range header {
		name = strings.TrimSpace(name)
		if _, exists := columns[name]; exists {
			return invalidUsage("CSV 存在重复列名")
		}
		columns[strings.Clone(name)] = i
	}
	for _, name := range []string{"时间", "类型", "令牌", "分组", "模型", "流", "输入 Token", "输出 Token", "缓存读取", "缓存写入", "耗时", "IP", "请求 ID", "详情"} {
		if _, ok := columns[name]; !ok {
			return invalidUsage("CSV 缺少列「" + name + "」")
		}
	}

	p.columns = columns
	return nil
}

// Find complete CSV records, not physical lines. A doubled quote toggles
// twice. The standard CSV reader validates syntax and column counts below.
func (p *usageCSV) feed(ctx context.Context, chunk []byte, last bool) error {
	raw := chunk
	if len(p.pending) > 0 {
		raw = append(p.pending, chunk...)
	}
	var quoted bool
	end, fields := 0, 1
	for i, c := range raw {
		if i-end >= maxUsageRecordBytes {
			return invalidUsage("CSV 单条记录过长，请检查引号和字段")
		}
		switch c {
		case '"':
			quoted = !quoted
		case ',':
			if !quoted {
				fields++
				if fields > 64 {
					return invalidUsage("CSV 列数超过 64 列")
				}
			}
		case '\n':
			if !quoted {
				end = i + 1
				fields = 1
			}
		}
	}
	if last {
		end = len(raw)
	}
	p.pending = bytes.Clone(raw[end:])
	if end == 0 {
		return nil
	}
	raw = raw[:end]
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return invalidUsage("请选择有效的 UTF-8 CSV 文件")
	}
	if p.columns == nil {
		raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	}
	reader := csv.NewReader(bytes.NewReader(raw))
	reader.ReuseRecord = true
	if p.columns == nil {
		if err := p.readHeader(reader); err != nil {
			return err
		}
	}
	columns, result := p.columns, p.data
	reader.FieldsPerRecord = len(columns)
	start, endTime := p.start, p.end
	for n := result.Count + 2; ; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		values, err := reader.Read()
		if err == io.EOF {
			break
		}
		bad := func(reason string) error {
			return invalidUsage(fmt.Sprintf("CSV 第 %d 条（含表头）%s", n, reason))
		}
		if err != nil {
			return bad("格式不正确，请检查引号和列数")
		}

		cell := func(name string) string { return strings.TrimSpace(values[columns[name]]) }
		token := cell("令牌")
		if token == "" || len(token) > 255 || (len(token) >= 3 && strings.EqualFold(token[:3], "sk-")) {
			return bad("令牌名称无效，请勿上传完整 Key")
		}
		if result.TokenName == "" {
			result.TokenName = strings.Clone(token)
		}
		if result.TokenName != token {
			return bad("含有其他令牌，请按单个令牌分别导出")
		}
		item := LineUsageRecord{UsedAt: cell("时间"), Type: cell("类型"), Group: cell("分组"), Model: cell("模型"), Duration: cell("耗时"), IP: cell("IP"), RequestID: cell("请求 ID"), Details: cell("详情")}
		at, err := time.Parse(time.DateTime, item.UsedAt)
		if err != nil || len(item.UsedAt) != 19 || at.Before(start) || at.After(endTime) {
			return bad("时间无效或不在所选时间段内")
		}
		if item.RequestID == "" || len(item.RequestID) > 160 || item.Model == "" || len(item.Model) > 255 || len(item.Group) > 255 ||
			len(item.Type) > 64 || len(item.Duration) > 64 || len(item.IP) > 64 || len(item.Details) > 4096 {
			return bad("缺少模型、请求 ID 或字段过长")
		}

		switch strings.ToLower(cell("流")) {
		case "是", "true", "1":
			item.Stream = true
		case "否", "false", "0":
		default:
			return bad("流式标记无效")
		}
		for _, field := range []struct {
			name  string
			value *int64
		}{
			{"输入 Token", &item.InputTokens}, {"输出 Token", &item.OutputTokens}, {"缓存读取", &item.CacheRead}, {"缓存写入", &item.CacheWrite},
		} {
			v, err := strconv.ParseUint(cell(field.name), 10, 53)
			if err != nil {
				return bad("「" + field.name + "」必须为非负整数")
			}
			*field.value = int64(v)
		}
		// Some upstream exports include pricing notes in the free-text field.
		if lineUsagePrivate.MatchString(item.Details) {
			item.Details = ""
		}

		if p.charges != nil {
			if err := p.charges.add(item); err != nil {
				return err
			}
		}
		if err := result.spool.add(item); err != nil {
			return err
		}
		result.Count++
		if result.ActualStart == "" || item.UsedAt < result.ActualStart {
			result.ActualStart = strings.Clone(item.UsedAt)
		}
		if item.UsedAt > result.ActualEnd {
			result.ActualEnd = strings.Clone(item.UsedAt)
		}
		result.sample(item)
	}
	return nil
}

func (p *usageCSV) finish(ctx context.Context) error {
	if p.data.Count == 0 {
		return invalidUsage("CSV 没有可导入的使用记录")
	}
	if err := p.data.spool.finish(ctx); err != nil {
		return err
	}
	if p.charges != nil {
		periods, err := p.charges.periods()
		if err != nil {
			return err
		}
		p.data.BillingPeriods = periods
	}
	slices.SortFunc(p.data.Records, func(a, b LineUsageRecord) int { return compareUsage(b, a) })
	return nil
}

func compareUsage(a, b LineUsageRecord) int {
	if a.UsedAt != b.UsedAt {
		return strings.Compare(a.UsedAt, b.UsedAt)
	}
	return strings.Compare(a.RequestID, b.RequestID)
}

// Keep only the newest records without sorting the entire upload.
type usageSample []LineUsageRecord

func (h usageSample) Len() int           { return len(h) }
func (h usageSample) Less(i, j int) bool { return compareUsage(h[i], h[j]) < 0 }
func (h usageSample) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *usageSample) Push(x any) {
	record, ok := x.(LineUsageRecord)
	if !ok {
		panic("usageSample: invalid element type")
	}
	*h = append(*h, record)
}

func (h *usageSample) Pop() any {
	old := *h
	last := old[len(old)-1]
	*h = old[:len(old)-1]
	return last
}

func (data *LineUsageImport) sample(r LineUsageRecord) {
	h := (*usageSample)(&data.Records)
	if len(*h) == lineUsageSample && compareUsage(r, (*h)[0]) <= 0 {
		return
	}
	// csv.Reader backs all fields with one string, including discarded columns.
	r.UsedAt, r.Type, r.Group, r.Model = strings.Clone(r.UsedAt), strings.Clone(r.Type), strings.Clone(r.Group), strings.Clone(r.Model)
	r.Duration, r.IP, r.RequestID, r.Details = strings.Clone(r.Duration), strings.Clone(r.IP), strings.Clone(r.RequestID), strings.Clone(r.Details)
	if len(*h) < lineUsageSample {
		heap.Push(h, r)
		return
	}
	(*h)[0] = r
	heap.Fix(h, 0)
}

func (s *DedicatedLineService) AdminUsageDates(ctx context.Context, userID, lineID, revision int64) ([]string, error) {
	return s.repo.AdminUsageDates(ctx, userID, lineID, revision)
}

func (s *DedicatedLineService) UsageBatches(ctx context.Context, userID int64) ([]LineUsageBatch, error) {
	return s.repo.UsageBatches(ctx, userID)
}
func (s *DedicatedLineService) UsageRecords(ctx context.Context, userID, batchID int64, page, size int) ([]LineUsageRecord, int64, error) {
	return s.repo.UsageRecords(ctx, userID, batchID, page, size)
}
