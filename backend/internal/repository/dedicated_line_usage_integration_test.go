//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

// Disable unrelated upstream polling and email delivery in the isolated fixture.
type usageOnlyRepo struct {
	service.DedicatedLineRepository
}

func (usageOnlyRepo) Due(context.Context) ([]int64, error) { return nil, nil }
func (usageOnlyRepo) DueTransferNotifications(context.Context) ([]service.LineTransfer, error) {
	return nil, nil
}

func usageFixture(t *testing.T) (*service.DedicatedLineService, service.DedicatedLineRepository, *service.DedicatedLine, int64) {
	t.Helper()
	ctx := context.Background()
	user := mustCreateUser(t, testEntClient(t), &service.User{Balance: 99})
	admin := mustCreateUser(t, testEntClient(t), &service.User{Role: service.RoleAdmin})
	t.Cleanup(func() {
		_, err := integrationDB.Exec("DELETE FROM dedicated_lines WHERE user_id=$1", user.ID)
		require.NoError(t, err)
		_, err = integrationDB.Exec("DELETE FROM users WHERE id IN ($1,$2)", user.ID, admin.ID)
		require.NoError(t, err)
	})
	repo := NewDedicatedLineRepository(integrationDB)
	l := &service.DedicatedLine{UserID: user.ID, KeyDigest: uuid.NewString(), EncryptedKey: "fixture", KeyTail: "1234",
		LineSettings: service.LineSettings{Name: "Test", Endpoint: "https://example.test", Cost: decimal.NewFromInt(1), Sale: decimal.NewFromInt(2)}}
	require.NoError(t, repo.Save(ctx, l))
	line, err := repo.Get(ctx, user.ID)
	require.NoError(t, err)
	s := service.ProvideDedicatedLineService(usageOnlyRepo{repo}, &AESEncryptor{key: make([]byte, 32)}, nil, &service.EmailService{}, nil)
	t.Cleanup(s.Stop)
	return s, repo, line, admin.ID
}

func TestDedicatedLineUsagePublishAndIsolation(t *testing.T) {
	s, r, l, admin := usageFixture(t)
	ctx := context.Background()
	const header = "时间,类型,令牌,分组,模型,流,输入 Token,输出 Token,缓存读取,缓存写入,费用,耗时,IP,请求 ID,详情\n"
	const row = "2026-12-17 12:00:00,消耗,demo,group,model,否,100,55,30,21,SECRET_FEE,2s,192.0.2.1,"
	in := service.LineUsageUpload{AdminID: admin, UserID: l.UserID, Revision: l.Revision, Start: "2026-12-11 00:00:00", End: "2026-12-17 23:59:59", File: []byte(header + row + "r1,ok\n" + row + "r2,ok")}
	preview, err := s.PreviewUsage(ctx, in)
	require.NoError(t, err)
	before, err := s.UsageBatches(ctx, l.UserID)
	require.NoError(t, err)
	require.Empty(t, before)
	in.PreviewToken = preview.PreviewToken
	result, err := s.ImportUsage(ctx, in)
	require.NoError(t, err)
	require.Equal(t, 2, result.Count)
	require.NotNil(t, result.ImportedAt)
	list, err := s.UsageBatches(ctx, l.UserID)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, in.Start, list[0].Start)
	require.Equal(t, in.End, list[0].End)
	for page := 1; page <= 3; page++ {
		data, total, err := s.UsageRecords(ctx, l.UserID, result.ID, page, 1)
		require.NoError(t, err)
		require.EqualValues(t, 2, total)
		if page == 3 {
			require.Empty(t, data)
		} else {
			require.Equal(t, preview.Records[page-1:page], data)
		}
	}
	_, _, err = s.UsageRecords(ctx, admin, result.ID, 1, 20)
	require.ErrorIs(t, err, service.ErrLineUsageMissing)
	_, err = s.ImportUsage(ctx, in)
	require.ErrorIs(t, err, service.ErrLineUsageDuplicate)
	// A partially overlapping upload must roll back the new rows as well.
	in.File = []byte(header + row + "r3,ok\n" + row + "r1,ok")
	preview, err = s.PreviewUsage(ctx, in)
	require.NoError(t, err)
	in.PreviewToken = preview.PreviewToken
	_, err = s.ImportUsage(ctx, in)
	require.ErrorIs(t, err, service.ErrLineUsageDuplicate)
	var count int
	require.NoError(t, integrationDB.QueryRow("SELECT count(*) FROM dedicated_line_usage_records WHERE request_id='r3'").Scan(&count))
	require.Zero(t, count)
	list, err = s.UsageBatches(ctx, l.UserID)
	require.NoError(t, err)
	require.Len(t, list, 1)
	after, err := r.Get(ctx, l.UserID)
	require.NoError(t, err)
	require.True(t, l.Balance.Equal(after.Balance))
	require.Equal(t, l.Revision, after.Revision)
	l.KeyDigest = uuid.NewString()
	require.NoError(t, r.Save(ctx, l))
	list, err = s.UsageBatches(ctx, l.UserID)
	require.NoError(t, err)
	require.Empty(t, list)
	_, _, err = s.UsageRecords(ctx, l.UserID, result.ID, 1, 20)
	require.ErrorIs(t, err, service.ErrLineUsageMissing)
	_, err = s.ImportUsage(ctx, in)
	require.ErrorIs(t, err, service.ErrLineChanged)
	require.NoError(t, r.Disable(ctx, l.UserID, l.Revision+1))
	_, err = s.PreviewUsage(ctx, in)
	require.ErrorIs(t, err, service.ErrLineUnavailable)
}
