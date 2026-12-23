package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	apperrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	LineUsageMaxBytes = 16 << 20
	lineUsageMaxRows  = 50000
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
	LineUsageBatch
	BillingPeriods []LineRecordPeriod `json:"billing_periods,omitempty"`
	Records        []LineUsageRecord  `json:"records"`
	PreviewToken   string             `json:"preview_token,omitempty"`
}

type LineUsageUpload struct {
	AdminID, UserID, LineID, Revision int64
	Start, End, PreviewToken          string
	File                              []byte
}

func invalidUsage(message string) error {
	return apperrors.BadRequest("LINE_USAGE_INVALID", message)
}

func parseLineUsage(in LineUsageUpload) (*LineUsageImport, error) {
	if len(in.File) == 0 || len(in.File) > LineUsageMaxBytes || !utf8.Valid(in.File) || bytes.IndexByte(in.File, 0) >= 0 {
		return nil, invalidUsage("请选择有效的 UTF-8 CSV 文件，大小不超过 16 MB")
	}
	start, err1 := time.Parse(time.DateTime, in.Start)
	end, err2 := time.Parse(time.DateTime, in.End)
	if err1 != nil || err2 != nil || end.Before(start) || start.Year() < 1 || len(in.Start) != 19 || len(in.End) != 19 {
		return nil, invalidUsage("请检查记录的起止时间")
	}
	reader := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(in.File, []byte("\xef\xbb\xbf"))))
	header, err := reader.Read()
	if err != nil || len(header) > 64 {
		return nil, invalidUsage("无法读取 CSV 表头，请使用专线导出的原始文件")
	}
	columns := make(map[string]int, len(header))
	for i, name := range header {
		name = strings.TrimSpace(name)
		if _, exists := columns[name]; exists {
			return nil, invalidUsage("CSV 存在重复列名")
		}
		columns[name] = i
	}
	for _, name := range []string{"时间", "类型", "令牌", "分组", "模型", "流", "输入 Token", "输出 Token", "缓存读取", "缓存写入", "耗时", "IP", "请求 ID", "详情"} {
		if _, ok := columns[name]; !ok {
			return nil, invalidUsage("CSV 缺少列「" + name + "」")
		}
	}
	result := &LineUsageImport{LineUsageBatch: LineUsageBatch{Start: in.Start, End: in.End}}
	seen := make(map[string]struct{})
	for n := 2; ; n++ {
		values, err := reader.Read()
		if err == io.EOF {
			break
		}
		bad := func(reason string) error {
			return invalidUsage(fmt.Sprintf("CSV 第 %d 条（含表头）%s", n, reason))
		}
		if err != nil {
			return nil, bad("格式不正确，请检查引号和列数")
		}
		if len(result.Records) >= lineUsageMaxRows {
			return nil, invalidUsage("单次最多导入 50,000 条，请分时段导出")
		}
		cell := func(name string) string { return strings.TrimSpace(values[columns[name]]) }
		token := cell("令牌")
		if token == "" || len(token) > 255 || strings.HasPrefix(strings.ToLower(token), "sk-") {
			return nil, bad("令牌名称无效，请勿上传完整 Key")
		}
		if result.TokenName == "" {
			result.TokenName = token
		}
		if result.TokenName != token {
			return nil, bad("含有其他令牌，请按单个令牌分别导出")
		}
		item := LineUsageRecord{UsedAt: cell("时间"), Type: cell("类型"), Group: cell("分组"), Model: cell("模型"), Duration: cell("耗时"), IP: cell("IP"), RequestID: cell("请求 ID"), Details: cell("详情")}
		at, err := time.Parse(time.DateTime, item.UsedAt)
		if err != nil || len(item.UsedAt) != 19 || at.Before(start) || at.After(end) {
			return nil, bad("时间无效或不在所选时间段内")
		}
		if item.RequestID == "" || len(item.RequestID) > 160 || item.Model == "" || len(item.Model) > 255 || len(item.Group) > 255 ||
			len(item.Type) > 64 || len(item.Duration) > 64 || len(item.IP) > 64 || len(item.Details) > 4096 {
			return nil, bad("缺少模型、请求 ID 或字段过长")
		}
		if _, ok := seen[item.RequestID]; ok {
			return nil, bad("请求 ID 重复")
		}
		seen[item.RequestID] = struct{}{}
		switch strings.ToLower(cell("流")) {
		case "是", "true", "1":
			item.Stream = true
		case "否", "false", "0":
		default:
			return nil, bad("流式标记无效")
		}
		for _, field := range []struct {
			name  string
			value *int64
		}{
			{"输入 Token", &item.InputTokens}, {"输出 Token", &item.OutputTokens}, {"缓存读取", &item.CacheRead}, {"缓存写入", &item.CacheWrite},
		} {
			v, err := strconv.ParseUint(cell(field.name), 10, 53)
			if err != nil {
				return nil, bad("「" + field.name + "」必须为非负整数")
			}
			*field.value = int64(v)
		}
		// Some upstream exports include pricing notes in the free-text field.
		if lineUsagePrivate.MatchString(item.Details) {
			item.Details = ""
		}
		result.Records = append(result.Records, item)
	}
	result.Count = len(result.Records)
	if result.Count == 0 {
		return nil, invalidUsage("CSV 没有可导入的使用记录")
	}
	slices.SortFunc(result.Records, func(a, b LineUsageRecord) int {
		if a.UsedAt != b.UsedAt {
			return strings.Compare(b.UsedAt, a.UsedAt)
		}
		return strings.Compare(b.RequestID, a.RequestID)
	})
	return result, nil
}

// A short-lived sealed receipt binds confirmation to the exact file, account,
// operator and binding shown in the preview. No drafts or raw files are saved.
func (s *DedicatedLineService) prepareLineUsage(ctx context.Context, in LineUsageUpload) (*DedicatedLine, *LineUsageImport, string, error) {
	l, err := s.repo.Get(ctx, in.LineID)
	if err != nil {
		return nil, nil, "", err
	}
	if l == nil || l.UserID != in.UserID || !l.Enabled {
		return nil, nil, "", ErrLineUnavailable
	}
	if l.Revision != in.Revision || in.AdminID <= 0 {
		return nil, nil, "", ErrLineChanged
	}
	data, err := parseLineUsage(in)
	if err != nil {
		return nil, nil, "", err
	}
	proof := fmt.Sprintf("line-usage-v1:%d:%d:%d:%d:%s:%s:%s:%x", in.AdminID, in.UserID, l.ID, l.Revision, l.KeyDigest, in.Start, in.End, sha256.Sum256(in.File))
	if l.BillsFromRecords() {
		data.BillingPeriods, err = l.priceUsage(data.Records)
		if err != nil {
			return nil, nil, "", err
		}
		snapshot, err := json.Marshal(data.BillingPeriods)
		if err != nil {
			return nil, nil, "", err
		}
		proof += fmt.Sprintf(":records:%x", sha256.Sum256(snapshot))
	}
	return l, data, proof, nil
}

func (s *DedicatedLineService) PreviewUsage(ctx context.Context, in LineUsageUpload) (*LineUsageImport, error) {
	l, data, proof, err := s.prepareLineUsage(ctx, in)
	if err != nil {
		return nil, err
	}
	if len(data.BillingPeriods) > 0 {
		starts := make([]time.Time, len(data.BillingPeriods))
		for i, period := range data.BillingPeriods {
			starts[i] = period.Start
		}
		paid, err := s.repo.HasPaidRecordPeriods(ctx, l, starts)
		if err != nil {
			return nil, err
		}
		if paid {
			return nil, ErrLineBillSettled
		}
	}
	data.PreviewToken, err = s.crypt.Encrypt(fmt.Sprintf("%d|%s", time.Now().Add(30*time.Minute).Unix(), proof))
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (s *DedicatedLineService) ImportUsage(ctx context.Context, in LineUsageUpload) (*LineUsageBatch, error) {
	if in.PreviewToken == "" || len(in.PreviewToken) > 1024 {
		return nil, errUsagePreview
	}
	plain, err := s.crypt.Decrypt(in.PreviewToken)
	if err != nil {
		return nil, errUsagePreview
	}
	exp, expected, ok := strings.Cut(plain, "|")
	deadline, err := strconv.ParseInt(exp, 10, 64)
	if !ok || err != nil || deadline <= time.Now().Unix() {
		return nil, errUsagePreview
	}
	l, data, proof, err := s.prepareLineUsage(ctx, in)
	if err != nil {
		return nil, err
	}
	if proof != expected {
		return nil, errUsagePreview
	}
	return s.repo.PublishUsage(ctx, l, in.AdminID, data)
}

func (s *DedicatedLineService) UsageBatches(ctx context.Context, userID int64) ([]LineUsageBatch, error) {
	return s.repo.UsageBatches(ctx, userID)
}
func (s *DedicatedLineService) UsageRecords(ctx context.Context, userID, batchID int64, page, size int) ([]LineUsageRecord, int64, error) {
	return s.repo.UsageRecords(ctx, userID, batchID, page, size)
}
