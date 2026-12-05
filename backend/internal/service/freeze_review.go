package service

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	pkgerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
)

const (
	FreezeReviewPending      = "pending"
	FreezeReviewReleasing    = "releasing"
	FreezeReviewReleased     = "released"
	maxFreezeReviewBatchSize = 100
)

var (
	ErrFreezeReviewNotFound       = pkgerrors.NotFound("FREEZE_REVIEW_NOT_FOUND", "Freeze review record not found")
	ErrFreezeReviewLocked         = pkgerrors.Conflict("FREEZE_REVIEW_LOCKED", "The reservation can no longer be released manually")
	errFreezeReviewInvalidRelease = pkgerrors.BadRequest("FREEZE_REVIEW_INVALID_RELEASE", "A release reason of 1 to 500 characters is required")
	errFreezeReviewInvalidBatch   = pkgerrors.BadRequest("FREEZE_REVIEW_INVALID_BATCH", "Select 1 to 100 distinct freeze review records")
)

type FreezeReviewFilter struct {
	User, Status  string
	GroupID       *int64
	From, To      *time.Time
	Limit, Offset int
}

type FreezeReviewRecord struct {
	ID            int64      `json:"id"`
	RequestID     string     `json:"request_id"`
	APIKeyID      int64      `json:"-"`
	UserID        int64      `json:"user_id"`
	UserEmail     string     `json:"user_email"`
	Username      string     `json:"username"`
	Amount        string     `json:"amount"`
	RequestedAt   time.Time  `json:"requested_at"`
	GroupID       *int64     `json:"group_id"`
	GroupName     string     `json:"group_name"`
	AccountID     *int64     `json:"account_id"`
	AccountName   string     `json:"account_name"`
	Status        string     `json:"status"`
	Reason        string     `json:"reason"`
	CanRelease    bool       `json:"can_release"`
	ReleasedBy    *int64     `json:"released_by"`
	Releaser      string     `json:"releaser"`
	ReleaseReason string     `json:"release_reason"`
	ReleasedAt    *time.Time `json:"released_at"`
}

type FreezeReviewGroup struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type FreezeReviewReleaseResult struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
}

type FreezeReviewRepository interface {
	ListFreezeReview(context.Context, FreezeReviewFilter) ([]FreezeReviewRecord, int64, error)
	FreezeReviewGroups(context.Context) ([]FreezeReviewGroup, error)
	FindFreezeReviewRef(context.Context, int64) (UsageSettlementRef, error)
	ReleaseFreezeReview(context.Context, UsageSettlementRef, int64, string) error
}

type FreezeReviewService struct {
	repo FreezeReviewRepository
	cfg  *config.Config
}

func NewFreezeReviewService(repo FreezeReviewRepository, cfg *config.Config) *FreezeReviewService {
	return &FreezeReviewService{repo: repo, cfg: cfg}
}

func (s *FreezeReviewService) List(ctx context.Context, filter FreezeReviewFilter) ([]FreezeReviewRecord, int64, error) {
	rows, total, err := s.repo.ListFreezeReview(ctx, filter)
	if err != nil {
		return nil, 0, err
	}
	for i := range rows {
		row := &rows[i]
		if !row.CanRelease {
			continue
		}
		name, _ := freezeReviewJournalName(row.RequestID, row.APIKeyID)
		hasFacts, err := s.hasJournalFacts(name)
		if err != nil {
			return nil, 0, err
		}
		if hasFacts {
			row.CanRelease = false
			row.Reason = "billing_evidence"
		}
	}
	return rows, total, nil
}

func (s *FreezeReviewService) Groups(ctx context.Context) ([]FreezeReviewGroup, error) {
	return s.repo.FreezeReviewGroups(ctx)
}

func (s *FreezeReviewService) Release(ctx context.Context, id, actor int64, reason string) error {
	reason = strings.TrimSpace(reason)
	if actor <= 0 || id <= 0 || !validFreezeReviewReleaseReason(reason) {
		return errFreezeReviewInvalidRelease
	}
	return s.release(ctx, id, actor, reason)
}

func (s *FreezeReviewService) BatchRelease(ctx context.Context, ids []int64, actor int64, reason string) ([]FreezeReviewReleaseResult, error) {
	reason = strings.TrimSpace(reason)
	if actor <= 0 || !validFreezeReviewReleaseReason(reason) {
		return nil, errFreezeReviewInvalidRelease
	}
	if len(ids) == 0 || len(ids) > maxFreezeReviewBatchSize {
		return nil, errFreezeReviewInvalidBatch
	}
	seen := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if _, duplicate := seen[id]; id <= 0 || duplicate {
			return nil, errFreezeReviewInvalidBatch
		}
		seen[id] = struct{}{}
	}

	results := make([]FreezeReviewReleaseResult, 0, len(ids))
	for _, id := range ids {
		result := FreezeReviewReleaseResult{ID: id, Status: "unconfirmed"}
		if ctx.Err() == nil {
			err := s.release(ctx, id, actor, reason)
			switch {
			case err == nil:
				result.Status = FreezeReviewReleased
			case errors.Is(err, ErrFreezeReviewLocked), errors.Is(err, ErrFreezeReviewNotFound):
				result.Status = "conflict"
			default:
				slog.ErrorContext(ctx, "freeze review batch release could not be confirmed", "freeze_review_id", id, "error", logredact.RedactText(err.Error()))
			}
		}
		results = append(results, result)
	}
	return results, nil
}

func validFreezeReviewReleaseReason(reason string) bool {
	return reason != "" && utf8.RuneCountInString(reason) <= 500 && !strings.ContainsRune(reason, 0)
}

func (s *FreezeReviewService) release(ctx context.Context, id, actor int64, reason string) error {
	ref, err := s.repo.FindFreezeReviewRef(ctx, id)
	if err != nil {
		return err
	}
	name, slot := freezeReviewJournalName(ref.RequestID, ref.APIKeyID)
	// The local recovery journal can already contain the final charge while
	// PostgreSQL still shows a missing snapshot.
	imageJournalLocks[slot].Lock()
	defer imageJournalLocks[slot].Unlock()
	hasFacts, err := s.hasJournalFacts(name)
	if err != nil {
		return err
	}
	if hasFacts {
		return ErrFreezeReviewLocked
	}
	return s.repo.ReleaseFreezeReview(ctx, ref, actor, reason)
}

func freezeReviewJournalName(requestID string, keyID int64) (string, int) {
	return imageJournalName(&UsageSettlementSnapshot{Command: UsageBillingCommand{RequestID: requestID, APIKeyID: keyID}})
}

func (s *FreezeReviewService) hasJournalFacts(name string) (bool, error) {
	_, err := os.Stat(filepath.Join(imageJournalDirectory(s.cfg), name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
