//go:build integration

package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestFreezeReviewFiltersAndConcurrentRelease(t *testing.T) {
	ctx := context.Background()
	r, snapshot, ref := imageReservationFixture(t)
	group := mustCreateGroup(t, testEntClient(t), &service.Group{Name: uuid.NewString(), Platform: service.PlatformGemini})
	reserveForFreezeReview(t, r, ref, snapshot.Command.UserID, snapshot.Command.AccountID)
	_, err := integrationDB.Exec(`UPDATE usage_settlements SET request_group_id=$2 WHERE request_id=$1`, ref.RequestID, group.ID)
	require.NoError(t, err)

	from, to := time.Now().Add(-4*time.Hour), time.Now().Add(-2*time.Hour)
	filter := service.FreezeReviewFilter{
		User: snapshotUserEmail(t, snapshot.Command.UserID), GroupID: &group.ID,
		From: &from, To: &to, Status: service.FreezeReviewPending, Limit: 10,
	}
	rows, total, err := r.ListFreezeReview(ctx, filter)
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Len(t, rows, 1)
	row := rows[0]
	require.True(t, row.CanRelease)
	require.Equal(t, ref.RequestID, row.RequestID)
	require.Equal(t, "2.00000000", row.Amount)
	require.Equal(t, &snapshot.Command.AccountID, row.AccountID)
	require.Equal(t, group.Name, row.GroupName)
	groups, err := r.FreezeReviewGroups(ctx)
	require.NoError(t, err)
	require.Contains(t, groups, service.FreezeReviewGroup{ID: group.ID, Name: group.Name})
	checkImageWallet(t, snapshot.Command.UserID, 98, 2)

	found, err := r.FindFreezeReviewRef(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, ref, found)
	const reason = "Confirmed that generation produced no result"
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- r.ReleaseFreezeReview(ctx, ref, snapshot.Command.UserID, reason)
		}()
	}
	wg.Wait()
	close(results)
	released := 0
	for err := range results {
		if err == nil {
			released++
		} else {
			require.ErrorIs(t, err, service.ErrFreezeReviewLocked)
		}
	}
	require.Equal(t, 1, released)
	checkImageWallet(t, snapshot.Command.UserID, 100, 0)
	require.ErrorIs(t, r.PrepareSettlement(ctx, snapshot), service.ErrUsageSettlementConflict)
	_, total, err = r.ListFreezeReview(ctx, filter)
	require.NoError(t, err)
	require.Zero(t, total)
	filter.Status = service.FreezeReviewReleased
	rows, total, err = r.ListFreezeReview(ctx, filter)
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Len(t, rows, 1)
	require.False(t, rows[0].CanRelease)
	require.Equal(t, &snapshot.Command.UserID, rows[0].ReleasedBy)
	require.Equal(t, reason, rows[0].ReleaseReason)
	require.NotNil(t, rows[0].ReleasedAt)
}

func TestFreezeReviewBillingEvidenceVideoAndRollback(t *testing.T) {
	ctx := context.Background()
	r, snapshot, ref := imageReservationFixture(t)
	userID := snapshot.Command.UserID
	reserveForFreezeReview(t, r, ref, userID, 0)
	filter := service.FreezeReviewFilter{User: snapshotUserEmail(t, userID), Limit: 10}
	readRow := func() service.FreezeReviewRecord {
		rows, _, err := r.ListFreezeReview(ctx, filter)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		return rows[0]
	}
	row := readRow()
	require.Nil(t, row.GroupID)
	require.Nil(t, row.AccountID)
	require.True(t, row.CanRelease)
	taskID, err := NewVideoTaskRepository(integrationDB).Create(ctx, &service.VideoTask{
		UserID: userID, APIKeyID: ref.APIKeyID, BillingID: ref.RequestID,
		AccountID: snapshot.Command.AccountID, SubmittedAt: time.Now(),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := integrationDB.Exec(`DELETE FROM video_tasks WHERE id=$1`, taskID)
		require.NoError(t, err)
	})
	require.Equal(t, "video_task", readRow().Reason)
	require.ErrorIs(t, r.ReleaseFreezeReview(ctx, ref, userID, "checked"), service.ErrFreezeReviewLocked)
	for _, status := range []string{service.VideoTaskSucceeded, service.VideoTaskFailed} {
		_, err := integrationDB.Exec(`UPDATE video_tasks SET status=$2 WHERE id=$1`, taskID, status)
		require.NoError(t, err)
		if status == service.VideoTaskSucceeded {
			require.False(t, readRow().CanRelease)
			require.ErrorIs(t, r.ReleaseFreezeReview(ctx, ref, userID, "checked"), service.ErrFreezeReviewLocked)
		}
	}
	require.True(t, readRow().CanRelease)
	_, err = integrationDB.Exec(`INSERT INTO usage_billing_dedup_archive
		(request_id,api_key_id,request_fingerprint,created_at) VALUES ($1,$2,'test',now())`, ref.RequestID, ref.APIKeyID)
	require.NoError(t, err)
	require.Equal(t, "billing_evidence", readRow().Reason)
	require.ErrorIs(t, r.ReleaseFreezeReview(ctx, ref, userID, "checked"), service.ErrFreezeReviewLocked)
	checkImageWallet(t, userID, 98, 2)
	_, err = integrationDB.Exec(`DELETE FROM usage_billing_dedup_archive WHERE request_id=$1`, ref.RequestID)
	require.NoError(t, err)
	_, err = integrationDB.Exec(`UPDATE users SET frozen_balance=0 WHERE id=$1`, userID)
	require.NoError(t, err)
	require.ErrorIs(t, r.ReleaseFreezeReview(ctx, ref, userID, "checked"), service.ErrFreezeReviewLocked)
	row = readRow()
	require.Equal(t, service.FreezeReviewPending, row.Status)
	require.Nil(t, row.ReleasedBy)
	require.Empty(t, row.ReleaseReason)
	checkImageWallet(t, userID, 98, 0)
}

func reserveForFreezeReview(t *testing.T, r *usageBillingRepository, ref service.UsageSettlementRef, userID, accountID int64) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, r.ReserveImageSettlement(ctx, ref, userID, nil, 2))
	dispatchCtx := context.WithValue(ctx, ctxkey.AccountID, accountID)
	require.NoError(t, r.MarkImageSettlementDispatched(dispatchCtx, ref))
	_, err := integrationDB.Exec(`UPDATE usage_settlements SET created_at=now()-interval '3 hours' WHERE request_id=$1`, ref.RequestID)
	require.NoError(t, err)
	_, err = r.ReviewExpiredSettlements(ctx)
	require.NoError(t, err)
}

func snapshotUserEmail(t *testing.T, userID int64) string {
	t.Helper()
	var email string
	require.NoError(t, integrationDB.QueryRow(`SELECT email FROM users WHERE id=$1`, userID).Scan(&email))
	return email
}
