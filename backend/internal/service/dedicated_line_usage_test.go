//go:build unit

package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const usageCSVHeader = "\ufeff\"时间\",类型,令牌,分组,模型,流,输入 Token,输出 Token,缓存读取,缓存写入,费用,耗时,IP,请求 ID,详情\r\n"
const usageCSVRow = "2026-12-17 15:05:30,消耗,demo,group,model,否,92,4224,0,0,secret-cost,86s,192.0.2.1,r1,\"大小 2048x2048, 品质 max, 生成数量 1\"\r\n"

func usageUpload() LineUsageUpload {
	return LineUsageUpload{AdminID: 7, UserID: 8, Revision: 1, Start: "2026-12-11 00:00:00", End: "2026-12-17 15:05:30", File: []byte(usageCSVHeader + usageCSVRow)}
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
