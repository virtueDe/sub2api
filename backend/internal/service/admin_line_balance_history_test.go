//go:build unit

package service

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

type balanceHistoryRedeemRepo struct {
	RedeemCodeRepository
	recharge RedeemCode
}

func (r balanceHistoryRedeemRepo) ListByUserPaginated(_ context.Context, _ int64, _ pagination.PaginationParams, _ string) ([]RedeemCode, *pagination.PaginationResult, error) {
	return []RedeemCode{r.recharge}, &pagination.PaginationResult{Total: 1}, nil
}

func (r balanceHistoryRedeemRepo) SumPositiveBalanceByUser(context.Context, int64) (float64, error) {
	return r.recharge.Value, nil
}

func TestAdminLineBalanceHistory(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.SQLite, db)))
	t.Cleanup(func() { _ = client.Close() })
	_, err = db.Exec(`
CREATE TABLE dedicated_line_transfers (id INTEGER, line_id INTEGER, user_id INTEGER, amount NUMERIC,
    status TEXT, created_at TIMESTAMP, processed_at TIMESTAMP);
CREATE TABLE check_in_records (id INTEGER, user_id INTEGER, reward NUMERIC, created_at TIMESTAMP);
CREATE TABLE user_affiliate_ledger (id INTEGER, user_id INTEGER, action TEXT, amount NUMERIC, created_at TIMESTAMP);
INSERT INTO dedicated_line_transfers VALUES
    (1, 10, 7, 12.34567891, 'completed', '2026-01-01 01:00:00', '2026-01-01 05:00:00'),
    (2, 11, 7, 3, 'returned', '2026-01-01 03:00:00', '2026-01-01 06:00:00'),
    (3, 11, 7, 0.00000001, 'pending', '2026-01-01 07:00:00', NULL),
    (4, 12, 8, 99, 'returned', '2026-01-01 08:00:00', '2026-01-01 09:00:00');
INSERT INTO check_in_records VALUES (1, 7, 1, '2026-01-01 02:00:00');
INSERT INTO user_affiliate_ledger VALUES (1, 7, 'transfer', 2, '2026-01-01 05:00:00');`)
	require.NoError(t, err)
	topUp := time.Date(2026, 1, 1, 4, 0, 0, 0, time.UTC)
	s := &adminServiceImpl{
		entClient: client,
		redeemCodeRepo: balanceHistoryRedeemRepo{recharge: RedeemCode{
			ID: 1, Type: RedeemTypeBalance, Value: 25, UsedAt: &topUp,
		}},
	}
	history := func(filter string, page, size, expectedTotal int) []RedeemCode {
		t.Helper()
		items, total, recharged, err := s.GetUserBalanceHistory(context.Background(), 7, page, size, filter)
		require.NoError(t, err)
		require.EqualValues(t, expectedTotal, total)
		require.Equal(t, 25.0, recharged)
		return items
	}

	// Crossing page boundaries must not lose a transfer, repeat it at completion,
	// or collapse the two movements of a returned application.
	var all []RedeemCode
	for page := 1; page <= 4; page++ {
		all = append(all, history("", page, 2, 7)...)
	}
	require.Len(t, all, 7)
	for i, kind := range []string{historyLineTransfer, historyLineReturn, RedeemTypeAffiliateBalance,
		RedeemTypeBalance, historyLineTransfer, RedeemTypeCheckInBalance, historyLineTransfer} {
		require.Equal(t, kind, all[i].Type)
		require.Equal(t, 7-i, all[i].UsedAt.Hour())
	}
	require.Equal(t, "pending", all[0].Status)
	require.Equal(t, -0.00000001, all[0].Value)
	require.Equal(t, "completed", all[6].Status)
	require.Equal(t, -12.34567891, all[6].Value)
	require.Equal(t, "DL-10", all[6].Code)
	require.EqualValues(t, 7, *all[6].UsedBy)
	require.Equal(t, "returned", all[4].Status)
	require.Equal(t, all[1].ID, all[4].ID)
	require.Equal(t, 3.0, all[1].Value)
	require.Equal(t, -3.0, all[4].Value)

	require.Equal(t, []RedeemCode{all[4]}, history(historyLineTransfer, 2, 1, 3))
	require.Equal(t, []RedeemCode{all[1]}, history(historyLineReturn, 1, 10, 1))
	require.Empty(t, history(historyLineReturn, 2, 1, 1))
	require.Equal(t, []RedeemCode{all[2]}, history(RedeemTypeAffiliateBalance, 1, 1, 1))
	require.Equal(t, []RedeemCode{all[5]}, history(RedeemTypeCheckInBalance, 1, 1, 1))

	require.NoError(t, db.Close())
	_, _, _, err = s.GetUserBalanceHistory(context.Background(), 7, 1, 10, historyLineTransfer)
	require.Error(t, err)
}
