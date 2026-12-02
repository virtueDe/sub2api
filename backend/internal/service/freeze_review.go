package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	pkgerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	FreezeReviewPending   = "pending"
	FreezeReviewReleasing = "releasing"
	FreezeReviewReleased  = "released"
)

var (
	ErrFreezeReviewNotFound = pkgerrors.NotFound("FREEZE_REVIEW_NOT_FOUND", "Freeze review record not found")
	ErrFreezeReviewLocked   = pkgerrors.Conflict("FREEZE_REVIEW_LOCKED", "The reservation can no longer be released manually")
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
	if actor <= 0 || id <= 0 || reason == "" || utf8.RuneCountInString(reason) > 500 || strings.ContainsRune(reason, 0) {
		return pkgerrors.BadRequest("FREEZE_REVIEW_INVALID_RELEASE", "A release reason of 1 to 500 characters is required")
	}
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
