//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	dbmigrations "github.com/Wei-Shaw/sub2api/migrations"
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
	lines, err := repo.List(ctx, user.ID)
	require.NoError(t, err)
	require.Len(t, lines, 1)
	line := lines[0]
	s := service.ProvideDedicatedLineService(usageOnlyRepo{repo}, &AESEncryptor{key: make([]byte, 32)}, nil, &service.EmailService{}, nil)
	t.Cleanup(s.Stop)
	return s, repo, line, admin.ID
}

func TestDedicatedLineUsagePublishAndIsolation(t *testing.T) {
	s, r, l, admin := usageFixture(t)
	ctx := context.Background()
	checkDates := func(want []string) {
		t.Helper()
		dates, err := s.AdminUsageDates(ctx, l.UserID, l.ID, l.Revision)
		require.NoError(t, err)
		require.Equal(t, want, dates)
	}
	const header = "时间,类型,令牌,分组,模型,流,输入 Token,输出 Token,缓存读取,缓存写入,费用,耗时,IP,请求 ID,详情\n"
	const fields = ",消耗,demo,group,model,否,100,55,30,21,SECRET_FEE,2s,192.0.2.1,"
	const row = "2026-12-17 12:04:05" + fields
	in := service.LineUsageUpload{AdminID: admin, UserID: l.UserID, LineID: l.ID, Revision: l.Revision, Start: "2026-12-11 00:00:00", End: "2026-12-17 23:59:59", File: []byte(header + row + "r1,ok\n" + row + "r2,ok")}
	preview, err := s.PreviewUsage(ctx, in)
	require.NoError(t, err)
	before, err := s.UsageBatches(ctx, l.UserID)
	require.NoError(t, err)
	require.Empty(t, before)
	checkDates([]string{})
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
	checkDates([]string{"2026-12-17 12:04:05"})
	_, err = s.AdminUsageDates(ctx, admin, l.ID, l.Revision)
	require.ErrorIs(t, err, service.ErrLineChanged)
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
	const earlier = "2026-12-12 23:59:59" + fields
	in.File = []byte(header + earlier + "r3,ok\n" + row + "r1,ok")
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
	checkDates([]string{"2026-12-17 12:04:05"})
	// Same day in two batches, with a gap between the actual usage dates.
	in.File = []byte(header + earlier + "r3,ok\n" + "2026-12-17 00:01:02" + fields + "r4,ok")
	preview, err = s.PreviewUsage(ctx, in)
	require.NoError(t, err)
	in.PreviewToken = preview.PreviewToken
	_, err = s.ImportUsage(ctx, in)
	require.NoError(t, err)
	checkDates([]string{"2026-12-17 00:01:02 – 12:04:05", "2026-12-12 23:59:59"})
	after, err := r.Get(ctx, l.ID)
	require.NoError(t, err)
	require.True(t, l.Balance.Equal(after.Balance))
	require.Equal(t, l.Revision, after.Revision)
	l.KeyDigest = uuid.NewString()
	require.NoError(t, r.Save(ctx, l))
	_, err = s.AdminUsageDates(ctx, l.UserID, l.ID, l.Revision)
	require.ErrorIs(t, err, service.ErrLineChanged)
	dates, err := s.AdminUsageDates(ctx, l.UserID, l.ID, l.Revision+1)
	require.NoError(t, err)
	require.Empty(t, dates)
	list, err = s.UsageBatches(ctx, l.UserID)
	require.NoError(t, err)
	require.Empty(t, list)
	_, _, err = s.UsageRecords(ctx, l.UserID, result.ID, 1, 20)
	require.ErrorIs(t, err, service.ErrLineUsageMissing)
	_, err = s.ImportUsage(ctx, in)
	require.ErrorIs(t, err, service.ErrLineChanged)
	require.NoError(t, r.Disable(ctx, l.UserID, l.ID, l.Revision+1))
	_, err = s.PreviewUsage(ctx, in)
	require.ErrorIs(t, err, service.ErrLineUnavailable)
}

func TestDedicatedLineMultipleBindingsUsageIsolation(t *testing.T) {
	s, r, first, admin := usageFixture(t)
	ctx := context.Background()
	second := *first
	second.ID, second.Revision, second.KeyDigest, second.Name = 0, 0, uuid.NewString(), "Second"
	require.NoError(t, r.Save(ctx, &second))
	lines, err := r.List(ctx, first.UserID)
	require.NoError(t, err)
	require.Len(t, lines, 2)
	second = *lines[1]
	const header = "时间,类型,令牌,分组,模型,流,输入 Token,输出 Token,缓存读取,缓存写入,费用,耗时,IP,请求 ID,详情\n"
	const row = "2026-12-17 12:00:00,消耗,demo,group,model,否,100,55,30,21,SECRET_FEE,2s,192.0.2.1,"
	publish := func(line *service.DedicatedLine, requestID string) *service.LineUsageBatch {
		t.Helper()
		in := service.LineUsageUpload{AdminID: admin, UserID: line.UserID, LineID: line.ID, Revision: line.Revision,
			Start: "2026-12-11 00:00:00", End: "2026-12-17 23:59:59", File: []byte(header + row + requestID + ",ok")}
		preview, err := s.PreviewUsage(ctx, in)
		require.NoError(t, err)
		in.PreviewToken = preview.PreviewToken
		result, err := s.ImportUsage(ctx, in)
		require.NoError(t, err)
		require.Equal(t, line.ID, result.LineID)
		require.Equal(t, line.Name, result.LineName)
		return result
	}
	requestID := "multi-" + uuid.NewString()
	batchA := publish(first, requestID)
	dates, err := s.AdminUsageDates(ctx, second.UserID, second.ID, second.Revision)
	require.NoError(t, err)
	require.Empty(t, dates)
	batchB := publish(&second, requestID)
	batches, err := s.UsageBatches(ctx, first.UserID)
	require.NoError(t, err)
	require.Len(t, batches, 2)
	require.Equal(t, second.ID, batches[0].LineID)
	require.Equal(t, first.ID, batches[1].LineID)
	first.KeyDigest = uuid.NewString()
	require.NoError(t, r.Save(ctx, first))
	batches, err = s.UsageBatches(ctx, first.UserID)
	require.NoError(t, err)
	require.Len(t, batches, 1)
	require.Equal(t, batchB.ID, batches[0].ID)
	_, _, err = s.UsageRecords(ctx, first.UserID, batchA.ID, 1, 20)
	require.ErrorIs(t, err, service.ErrLineUsageMissing)
	rows, total, err := s.UsageRecords(ctx, first.UserID, batchB.ID, 1, 20)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.EqualValues(t, 1, total)
	require.NoError(t, r.Disable(ctx, second.UserID, second.ID, second.Revision))
	batches, err = s.UsageBatches(ctx, first.UserID)
	require.NoError(t, err)
	require.Empty(t, batches)
}

func TestDedicatedLineMultipleBindingsMigrationPreservesHistory(t *testing.T) {
	ctx := context.Background()
	tx := testTx(t)
	// Recreate the deployed single-line schema without changing the shared fixture.
	_, err := tx.ExecContext(ctx, `CREATE SCHEMA dedicated_line_migration_test;
 SET LOCAL search_path TO dedicated_line_migration_test;
 CREATE TABLE users (id BIGINT PRIMARY KEY);
 INSERT INTO users VALUES (1)`)
	require.NoError(t, err)
	for _, name := range []string{"262_dedicated_lines.sql", "265_dedicated_line_usage.sql"} {
		migration, readErr := dbmigrations.FS.ReadFile(name)
		require.NoError(t, readErr)
		_, err = tx.ExecContext(ctx, string(migration))
		require.NoError(t, err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO dedicated_lines
 (id,user_id,name,endpoint,encrypted_key,key_digest,key_tail,model,cost_price,sale_price)
 VALUES (11,1,'Existing','https://example.test','encrypted','first','1234','',1,2);
 INSERT INTO dedicated_line_usage_batches
 (id,line_id,key_digest,token_name,period_start,period_end,record_count,imported_by)
 VALUES (21,11,'first','existing','2026-12-01','2026-12-02',1,1);
 INSERT INTO dedicated_line_usage_records
 (batch_id,request_id,used_at,usage_type,group_name,model,stream,input_tokens,output_tokens,cache_read,cache_write,duration,client_ip,details)
 VALUES (21,'shared-request','2026-12-01 12:00:00','usage','group','model',false,100,55,30,21,'2s','192.0.2.1','existing details')`)
	require.NoError(t, err)
	migration, err := dbmigrations.FS.ReadFile("266_dedicated_line_multiple_per_user.sql")
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	var lineID, batchID, inputTokens int64
	var details string
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT line_id,batch_id,input_tokens,details
 FROM dedicated_line_usage_records WHERE request_id='shared-request'`).Scan(&lineID, &batchID, &inputTokens, &details))
	require.EqualValues(t, 11, lineID)
	require.EqualValues(t, 21, batchID)
	require.EqualValues(t, 100, inputTokens)
	require.Equal(t, "existing details", details)
	_, err = tx.ExecContext(ctx, `INSERT INTO dedicated_lines
 (id,user_id,name,endpoint,encrypted_key,key_digest,key_tail,model,cost_price,sale_price)
 VALUES (12,1,'Second','https://example.test','encrypted','second','5678','',1,2);
 INSERT INTO dedicated_line_usage_batches
 (id,line_id,key_digest,token_name,period_start,period_end,record_count,imported_by)
 VALUES (22,12,'second','second','2026-12-01','2026-12-02',1,1),
        (23,11,'first','next','2026-12-02','2026-12-03',1,1);
 INSERT INTO dedicated_line_usage_records
 SELECT 22,request_id,used_at,usage_type,group_name,model,stream,input_tokens,output_tokens,cache_read,cache_write,duration,client_ip,details,12
 FROM dedicated_line_usage_records WHERE line_id=11`)
	require.NoError(t, err)
	assertConstraint := func(query, constraint string) {
		t.Helper()
		_, err := tx.ExecContext(ctx, "SAVEPOINT constraint_check")
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, query)
		require.ErrorContains(t, err, constraint)
		_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT constraint_check")
		require.NoError(t, err)
	}
	// Existing request IDs still prevent duplicate imports on the same line.
	assertConstraint(`INSERT INTO dedicated_line_usage_records
 SELECT 23,request_id,used_at,usage_type,group_name,model,stream,input_tokens,output_tokens,cache_read,cache_write,duration,client_ip,details,line_id
 FROM dedicated_line_usage_records WHERE line_id=11`, "dedicated_line_usage_records_pkey")
	// A record cannot claim a different line from the batch it belongs to.
	assertConstraint(`INSERT INTO dedicated_line_usage_records
 SELECT batch_id,'wrong-line',used_at,usage_type,group_name,model,stream,input_tokens,output_tokens,cache_read,cache_write,duration,client_ip,details,12
 FROM dedicated_line_usage_records WHERE line_id=11`, "dedicated_line_usage_records_batch_line_fkey")
	_, err = tx.ExecContext(ctx, "DELETE FROM dedicated_line_usage_batches WHERE id=21")
	require.NoError(t, err)
	var count int
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT count(*) FROM dedicated_line_usage_records").Scan(&count))
	require.Equal(t, 1, count)
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT line_id FROM dedicated_line_usage_records").Scan(&lineID))
	require.EqualValues(t, 12, lineID)
}
