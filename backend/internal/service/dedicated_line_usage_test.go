//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const usageCSVHeader = "\ufeff\"时间\",类型,令牌,分组,模型,流,输入 Token,输出 Token,缓存读取,缓存写入,费用,耗时,IP,请求 ID,详情\r\n"
const usageCSVRow = "2026-12-17 15:05:30,消耗,demo,group,model,否,92,4224,0,0,secret-cost,86s,192.0.2.1,r1,\"大小 2048x2048, 品质 max, 生成数量 1\"\r\n"

func usageUpload() LineUsageUpload {
	return LineUsageUpload{AdminID: 7, UserID: 8, Revision: 1, Start: "2026-12-11 00:00:00", End: "2026-12-17 15:05:30", File: []byte(usageCSVHeader + usageCSVRow)}
}

func parseLineUsage(in LineUsageUpload) (*LineUsageImport, error) {
	p, err := newUsageCSV(in, &DedicatedLine{})
	if err != nil {
		return nil, err
	}
	defer p.data.spool.close()
	if err = p.feed(context.Background(), in.File, true); err != nil {
		return nil, err
	}
	return p.data, p.finish(context.Background())
}

func TestDedicatedLineUsageParseExport(t *testing.T) {
	in := usageUpload()
	in.File = append(in.File, []byte("2026-12-11 00:00:00,消耗,demo,group,model,是,1,2,3,4,secret-fee,3s,192.0.2.2,r2,成本 12.34\n")...)
	p, err := parseLineUsage(in)
	require.NoError(t, err)
	require.Equal(t, "demo", p.TokenName)
	require.Len(t, p.Records, 2)
	require.Equal(t, "大小 2048x2048, 品质 max, 生成数量 1", p.Records[0].Details)
	require.EqualValues(t, 4224, p.Records[0].OutputTokens)
	require.True(t, p.Records[1].Stream)
	require.Empty(t, p.Records[1].Details)
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	for _, hidden := range []string{"费用", "secret-cost", "secret-fee", "12.34", "cost", "fee"} {
		require.NotContains(t, string(raw), hidden)
	}
}

func TestDedicatedLineUsageRejectInvalidFiles(t *testing.T) {
	for name, content := range map[string]string{
		"empty":             usageCSVHeader,
		"invalid utf8":      usageCSVHeader + "\xff",
		"missing header":    strings.Replace(usageCSVHeader, "请求 ID", "未知", 1) + usageCSVRow,
		"duplicate header":  strings.Replace(usageCSVHeader, "费用", "模型", 1) + usageCSVRow,
		"mixed tokens":      usageCSVHeader + usageCSVRow + strings.Replace(usageCSVRow, "demo", "other", 1),
		"bad token":         usageCSVHeader + strings.Replace(usageCSVRow, "demo", "sk-secret", 1),
		"date outside":      usageCSVHeader + strings.Replace(usageCSVRow, "15:05:30", "15:05:31", 1),
		"negative tokens":   usageCSVHeader + strings.Replace(usageCSVRow, "4224", "-1", 1),
		"duplicate request": usageCSVHeader + usageCSVRow + usageCSVRow,
		"blank request":     usageCSVHeader + strings.Replace(usageCSVRow, "r1", "", 1),
		"invalid csv":       usageCSVHeader + "one,two",
	} {
		t.Run(name, func(t *testing.T) {
			in := usageUpload()
			in.File = []byte(content)
			_, err := parseLineUsage(in)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "secret")
		})
	}
}

func TestDedicatedLineUsageReceiptIsBoundToPreview(t *testing.T) {
	ctx := context.Background()
	repo := &lineTestRepo{
		line:       &DedicatedLine{ID: 5, UserID: 8, Enabled: true, KeyDigest: "abc", LineSettings: LineSettings{Revision: 1}},
		extraLines: []*DedicatedLine{{ID: 6, UserID: 8, Enabled: true, KeyDigest: "def", LineSettings: LineSettings{Revision: 1}}},
	}
	s := &DedicatedLineService{repo: repo, crypt: lineTestCrypt{}}
	t.Cleanup(s.usage.stop)
	in := usageUpload()
	in.LineID = 5
	_, err := s.ImportUsage(ctx, in)
	require.ErrorIs(t, err, errUsagePreview)
	p, err := s.PreviewUsage(ctx, in)
	require.NoError(t, err)
	in.PreviewToken = p.PreviewToken
	for _, change := range []func(*LineUsageUpload){
		func(v *LineUsageUpload) { v.LineID = 6 },
		func(v *LineUsageUpload) { v.AdminID++ },
		func(v *LineUsageUpload) { v.File = []byte(strings.Replace(string(in.File), "4224", "4225", 1)) },
		func(v *LineUsageUpload) { v.Start = "2026-12-10 00:00:00" },
		func(v *LineUsageUpload) { v.PreviewToken = "encrypted:1|expired" },
	} {
		altered := in
		change(&altered)
		_, err = s.ImportUsage(ctx, altered)
		require.ErrorIs(t, err, errUsagePreview)
	}
	foreign := in
	foreign.UserID++
	_, err = s.PreviewUsage(ctx, foreign)
	require.ErrorIs(t, err, ErrLineUnavailable)
	_, err = s.ImportUsage(ctx, foreign)
	require.ErrorIs(t, err, ErrLineUnavailable)
	repo.line.KeyDigest = "replacement"
	_, err = s.ImportUsage(ctx, in)
	require.ErrorIs(t, err, errUsagePreview)
}

func TestDedicatedLineUsageChunkBoundariesAndOwnership(t *testing.T) {
	ctx := context.Background()
	l := &DedicatedLine{ID: 5, UserID: 8, Enabled: true, KeyDigest: "abc", LineSettings: LineSettings{Revision: 1}}
	s := &DedicatedLineService{repo: &lineTestRepo{line: l}, crypt: lineTestCrypt{}}
	t.Cleanup(s.usage.stop)
	in := usageUpload()
	in.LineID = l.ID
	raw := []byte(usageCSVHeader + strings.Replace(usageCSVRow, "大小", "分行\r\n\"\"尺寸\"\"", 1) + strings.TrimSuffix(strings.Replace(usageCSVRow, "r1", "r2", 1), "\r\n"))
	in.TotalBytes = int64(len(raw))
	// Split both UTF-8 and quoted newlines across HTTP requests.
	var p *LineUsageImport
	for offset := 0; offset < len(raw); offset += 17 {
		in.Offset = int64(offset)
		in.File = raw[offset:min(len(raw), offset+17)]
		var err error
		p, err = s.PreviewUsage(ctx, in)
		require.NoError(t, err)
		in.UploadID = p.UploadID
		if offset == 0 {
			wrong := in
			wrong.Offset = 17
			wrong.AdminID++
			_, err = s.PreviewUsage(ctx, wrong)
			require.ErrorIs(t, err, errUsagePreview)
			_, err = s.PreviewUsage(ctx, in)
			require.ErrorIs(t, err, errUsagePreview)
		}
	}
	require.Len(t, p.Records, 2)
	require.Contains(t, p.Records[1].Details, "分行\n\"尺寸\"")
	require.NotEmpty(t, p.PreviewToken)
	spool, err := io.ReadAll(io.NewSectionReader(p.spool.file, 0, 1<<20))
	require.NoError(t, err)
	require.NotEmpty(t, spool)
	require.False(t, bytes.Contains(spool, []byte("secret-cost")))
	_, err = s.UsageImportStatus(in.AdminID+1, in.UserID, p.UploadID)
	require.ErrorIs(t, err, errUsagePreview)
	require.ErrorIs(t, s.DiscardUsagePreview(in.AdminID, in.UserID+1, p.UploadID), errUsagePreview)
	s.usage.mu.Lock()
	s.usage.expireLocked(time.Now().Add(time.Hour))
	s.usage.mu.Unlock()
	_, err = p.spool.file.Stat()
	require.Error(t, err)
	_, err = os.Stat(p.spool.file.Name())
	require.ErrorIs(t, err, os.ErrNotExist)
	in.File = nil
	in.PreviewToken = p.PreviewToken
	_, err = s.StartUsageImport(ctx, in)
	require.ErrorIs(t, err, errUsagePreview)
}

func TestDedicatedLineUsageSampleAndCrossRunDuplicates(t *testing.T) {
	ctx := context.Background()
	const count = usageIDRunSize*2 + 3
	p, err := newUsageCSV(usageUpload(), &DedicatedLine{})
	require.NoError(t, err)
	defer p.data.spool.close()
	for n := 0; n < count; n++ {
		id := fmt.Sprintf("req-%07d", n)
		require.NoError(t, p.data.spool.ids.add(id))
		p.data.sample(LineUsageRecord{UsedAt: "2026-12-17 12:00:00", RequestID: id})
	}
	require.Len(t, p.data.Records, lineUsageSample)
	require.Equal(t, fmt.Sprintf("req-%07d", count-lineUsageSample), p.data.Records[0].RequestID)
	require.NoError(t, p.data.spool.ids.add("req-0000010"))
	require.ErrorContains(t, p.data.spool.ids.verify(ctx), "重复")
}

func TestDedicatedLineUsageRejectsUnboundedOrTruncatedData(t *testing.T) {
	ctx := context.Background()
	p, err := newUsageCSV(usageUpload(), &DedicatedLine{})
	require.NoError(t, err)
	defer p.data.spool.close()
	require.NoError(t, p.feed(ctx, []byte(usageCSVHeader+usageCSVRow), true))
	require.NoError(t, p.finish(ctx))
	p.data.Count++
	require.Error(t, p.data.ForEachRecord(ctx, func(LineUsageRecord) error { return nil }))
	broken, err := newUsageCSV(usageUpload(), &DedicatedLine{})
	require.NoError(t, err)
	defer broken.data.spool.close()
	require.NoError(t, broken.feed(ctx, []byte(usageCSVHeader+"\""), false))
	require.ErrorContains(t, broken.feed(ctx, bytes.Repeat([]byte("x"), maxUsageRecordBytes), false), "过长")
}
