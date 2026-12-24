//go:build integration

package repository

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

// Explicit opt-in: this creates and indexes a million rows in the isolated
// testcontainers database. Generate one chunk at a time, never a giant fixture.
func TestDedicatedLineUsageMillion(t *testing.T) {
	if os.Getenv("SUB2API_TEST_MILLION_USAGE") != "1" {
		t.Skip("set SUB2API_TEST_MILLION_USAGE=1 for the volume test")
	}
	s, r, l, admin := usageFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	t.Cleanup(func() {
		_, err := integrationDB.Exec("DELETE FROM dedicated_line_bills WHERE user_id=$1", l.UserID)
		require.NoError(t, err)
	})
	cost, sale := decimal.RequireFromString("0.001"), decimal.RequireFromString("0.02")
	l.ModelPrices = []service.LineModelPrice{{Model: "model", Cost: &cost, Sale: &sale}}
	l.BillingMode, l.SettlementCycle, l.SettlementMethod = "runpay", "daily", "records"
	require.NoError(t, r.Save(ctx, l))
	l, err := r.Get(ctx, l.ID)
	require.NoError(t, err)
	const total = 1_000_000
	const header = "时间,类型,令牌,分组,模型,流,输入 Token,输出 Token,缓存读取,缓存写入,费用,耗时,IP,请求 ID,详情\n"
	const prefix = "2026-12-17 12:00:00,消耗,demo,group,model,否,100,55,30,21,SECRET_FEE,2s,192.0.2.1,"
	suffix := "," + strings.Repeat("d", 190) + "\n"
	size := int64(len(header) + (len(prefix)+7+len(suffix))*total)
	require.Greater(t, size, int64(256<<20))
	in := service.LineUsageUpload{AdminID: admin, UserID: l.UserID, LineID: l.ID, Revision: l.Revision, Start: "2026-12-11 00:00:00", End: "2026-12-17 23:59:59", TotalBytes: size}
	start := time.Now()
	var stats runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&stats)
	base, peak := stats.HeapAlloc, stats.HeapAlloc
	sample := func() {
		runtime.ReadMemStats(&stats)
		peak = max(peak, stats.HeapAlloc)
	}
	buf := bytes.NewBuffer(make([]byte, 0, service.LineUsageChunkBytes+512))
	buf.WriteString(header)
	var preview *service.LineUsageImport
	for i := 1; i <= total; i++ {
		fmt.Fprintf(buf, "%s%07d%s", prefix, i, suffix)
		if buf.Len() < service.LineUsageChunkBytes && i != total {
			continue
		}
		n := min(buf.Len(), service.LineUsageChunkBytes)
		in.File = buf.Bytes()[:n]
		preview, err = s.PreviewUsage(ctx, in)
		require.NoError(t, err)
		in.UploadID = preview.UploadID
		in.Offset += int64(n)
		rest := bytes.Clone(buf.Bytes()[n:])
		buf.Reset()
		buf.Write(rest)
		sample()
	}
	require.Equal(t, size, in.Offset)
	require.Equal(t, total, preview.Count)
	require.Len(t, preview.Records, 200)
	require.Equal(t, "1000000", preview.Records[0].RequestID)
	require.Len(t, preview.BillingPeriods, 1)
	require.Equal(t, "20000", preview.BillingPeriods[0].Amount.String())
	t.Logf("preview bytes=%d rows=%d sample=%d elapsed=%v", size, total, len(preview.Records), time.Since(start))
	in.PreviewToken, in.File = preview.PreviewToken, nil
	start = time.Now()
	job, err := s.StartUsageImport(ctx, in)
	require.NoError(t, err)
	var probes int
	var worst, sum time.Duration
	checked := false
	for job.Batch == nil {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
		job, err = s.UsageImportStatus(admin, l.UserID, in.UploadID)
		require.NoError(t, err)
		before := time.Now()
		var id int64
		require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT id FROM users WHERE id=$1", l.UserID).Scan(&id))
		elapsed := time.Since(before)
		worst = max(worst, elapsed)
		sum += elapsed
		probes++
		sample()
		if !checked && job.Processed > 10000 && job.Processed < total/2 {
			visible, err := s.UsageBatches(ctx, l.UserID)
			require.NoError(t, err)
			require.Empty(t, visible)
			ping, stop := context.WithTimeout(ctx, 2*time.Second)
			_, err = integrationDB.ExecContext(ping, "UPDATE dedicated_lines SET attempted_at=attempted_at WHERE id=$1", l.ID)
			stop()
			require.NoError(t, err)
			checked = true
		}
	}
	t.Logf("publish rows=%d elapsed=%v heap_delta_sampled=%.1f MiB concurrent_reads=%d mean=%v max=%v", job.Batch.Count, time.Since(start), float64(peak-base)/(1<<20), probes, sum/time.Duration(probes), worst)
	require.True(t, checked)
	require.Equal(t, total, job.Batch.Count)
	require.EqualValues(t, total, job.Processed)
	var actual int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT count(*) FROM dedicated_line_usage_records WHERE batch_id=$1", job.Batch.ID).Scan(&actual))
	require.EqualValues(t, total, actual)
	bills, err := r.ListRunpayBills(ctx, l.UserID, 1, 10)
	require.NoError(t, err)
	require.Len(t, bills.Items, 1)
	require.EqualValues(t, total, bills.Items[0].UsageCount)
	require.Equal(t, "20000", bills.Items[0].Amount.String())
}

func TestDedicatedLineUsageDisableDuringCopy(t *testing.T) {
	s, repo, line, admin := usageFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var body bytes.Buffer
	body.WriteString("时间,类型,令牌,分组,模型,流,输入 Token,输出 Token,缓存读取,缓存写入,耗时,IP,请求 ID,详情\n")
	for i := 0; i < 40960; i++ {
		fmt.Fprintf(&body, "2026-12-17 12:00:00,消耗,demo,g,m,否,0,1,0,0,2s,192.0.2.1,id%d,ok\n", i)
	}
	in := service.LineUsageUpload{AdminID: admin, UserID: line.UserID, LineID: line.ID, Revision: line.Revision, Start: "2026-12-17 00:00:00", End: "2026-12-17 23:59:59", File: body.Bytes()}
	preview, err := s.PreviewUsage(ctx, in)
	require.NoError(t, err)
	in.File, in.PreviewToken = nil, preview.PreviewToken
	job, err := s.StartUsageImport(ctx, in)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		state, err := s.UsageImportStatus(admin, line.UserID, job.UploadID)
		return err == nil && state.Processed >= 4096 && state.Batch == nil
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, repo.Disable(ctx, line.UserID, line.ID, line.Revision))
	require.Eventually(t, func() bool {
		_, err := s.UsageImportStatus(admin, line.UserID, job.UploadID)
		return errors.Is(err, service.ErrLineChanged)
	}, 5*time.Second, 20*time.Millisecond)
	var records int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT count(*) FROM dedicated_line_usage_records WHERE line_id=$1", line.ID).Scan(&records))
	require.Zero(t, records)
}
