package service

import (
	"context"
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
