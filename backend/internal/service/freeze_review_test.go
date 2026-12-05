package service

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type freezeReviewJournalRepo struct {
	FreezeReviewRepository
	ref      UsageSettlementRef
	released bool
}

func (r *freezeReviewJournalRepo) ListFreezeReview(context.Context, FreezeReviewFilter) ([]FreezeReviewRecord, int64, error) {
	return []FreezeReviewRecord{{ID: 1, RequestID: r.ref.RequestID, APIKeyID: r.ref.APIKeyID, CanRelease: true}}, 1, nil
}

func (r *freezeReviewJournalRepo) FindFreezeReviewRef(context.Context, int64) (UsageSettlementRef, error) {
	return r.ref, nil
}

func (r *freezeReviewJournalRepo) ReleaseFreezeReview(context.Context, UsageSettlementRef, int64, string) error {
	r.released = true
	return nil
}

func TestFreezeReviewRespectsUnreplayedSettlementFacts(t *testing.T) {
	cfg := &config.Config{}
	cfg.Pricing.DataDir = t.TempDir()
	repo := &freezeReviewJournalRepo{ref: UsageSettlementRef{RequestID: "settlement:pending", APIKeyID: 1}}
	svc := NewFreezeReviewService(repo, cfg)
	path, err := saveImageSettlementFacts(cfg, &UsageSettlementSnapshot{
		Command: UsageBillingCommand{RequestID: repo.ref.RequestID, APIKeyID: repo.ref.APIKeyID},
	})
	require.NoError(t, err)

	ctx := context.Background()
	rows, total, err := svc.List(ctx, FreezeReviewFilter{})
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Len(t, rows, 1)
	require.False(t, rows[0].CanRelease)
	require.Equal(t, "billing_evidence", rows[0].Reason)
	require.ErrorIs(t, svc.Release(ctx, 1, 2, "Verified failure"), ErrFreezeReviewLocked)
	require.False(t, repo.released)

	require.NoError(t, os.Remove(path))
	require.NoError(t, svc.Release(ctx, 1, 2, "Verified failure"))
	require.True(t, repo.released)
}

type freezeReviewBatchRepo struct {
	FreezeReviewRepository
	lookups []int64
	refunds []UsageSettlementRef
	reason  string
	actor   int64
}

func (r *freezeReviewBatchRepo) FindFreezeReviewRef(_ context.Context, id int64) (UsageSettlementRef, error) {
	r.lookups = append(r.lookups, id)
	switch id {
	case 1:
		return UsageSettlementRef{RequestID: "settlement:journal", APIKeyID: 1}, nil
	case 2:
		return UsageSettlementRef{}, ErrFreezeReviewNotFound
	case 3:
		return UsageSettlementRef{}, errors.New("storage temporarily unavailable")
	default:
		return UsageSettlementRef{RequestID: "settlement:releasable", APIKeyID: 1}, nil
	}
}

func (r *freezeReviewBatchRepo) ReleaseFreezeReview(_ context.Context, ref UsageSettlementRef, actor int64, reason string) error {
	r.refunds = append(r.refunds, ref)
	r.actor = actor
	r.reason = reason
	return nil
}

func TestFreezeReviewBatchReleaseReportsEachResult(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{}
	cfg.Pricing.DataDir = t.TempDir()
	repo := &freezeReviewBatchRepo{}
	svc := NewFreezeReviewService(repo, cfg)
	_, err := saveImageSettlementFacts(cfg, &UsageSettlementSnapshot{
		Command: UsageBillingCommand{RequestID: "settlement:journal", APIKeyID: 1},
	})
	require.NoError(t, err)

	results, err := svc.BatchRelease(ctx, []int64{1, 2, 3, 4}, 10, "  Verified failure  ")
	require.NoError(t, err)
	require.Equal(t, []FreezeReviewReleaseResult{
		{ID: 1, Status: "conflict"},
		{ID: 2, Status: "conflict"},
		{ID: 3, Status: "unconfirmed"},
		{ID: 4, Status: FreezeReviewReleased},
	}, results)
	require.Equal(t, []UsageSettlementRef{{RequestID: "settlement:releasable", APIKeyID: 1}}, repo.refunds)
	require.EqualValues(t, 10, repo.actor)
	require.Equal(t, "Verified failure", repo.reason)
}

func TestFreezeReviewBatchReleaseValidatesAllSelectionsBeforeRelease(t *testing.T) {
	ctx := context.Background()
	repo := &freezeReviewBatchRepo{}
	svc := NewFreezeReviewService(repo, &config.Config{})

	for _, ids := range [][]int64{nil, {4, 4}, {4, 0}, make([]int64, maxFreezeReviewBatchSize+1)} {
		_, err := svc.BatchRelease(ctx, ids, 10, "Verified failure")
		require.ErrorIs(t, err, errFreezeReviewInvalidBatch)
	}
	_, err := svc.BatchRelease(ctx, []int64{4}, 10, "  ")
	require.ErrorIs(t, err, errFreezeReviewInvalidRelease)
	require.Empty(t, repo.lookups)
	require.Empty(t, repo.refunds)
}
