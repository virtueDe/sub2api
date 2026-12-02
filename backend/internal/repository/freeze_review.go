package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func NewFreezeReviewRepository(db *sql.DB) service.FreezeReviewRepository {
	return &usageBillingRepository{db: db}
}

const freezeReviewVisible = `s.reserved_amount > 0 AND (
	s.state = 'needs_review' OR (s.freeze_review_at IS NOT NULL AND s.state IN ('release_pending','released'))
)`

const freezeReviewHasBilling = `(
	s.snapshot IS NOT NULL OR s.charged_at IS NOT NULL
	OR EXISTS (SELECT 1 FROM usage_logs l WHERE l.request_id=s.request_id AND l.api_key_id=s.api_key_id)
	OR EXISTS (SELECT 1 FROM usage_billing_dedup d WHERE d.request_id=s.request_id AND d.api_key_id=s.api_key_id)
	OR EXISTS (SELECT 1 FROM usage_billing_dedup_archive d WHERE d.request_id=s.request_id AND d.api_key_id=s.api_key_id)
)`

const freezeReviewVideoBlocked = `EXISTS (
	SELECT 1 FROM video_tasks t
	WHERE t.billing_id=s.request_id AND t.api_key_id=s.api_key_id AND t.user_id=s.user_id
	AND (t.status IN ('in_progress','succeeded') OR t.actual_cost IS NOT NULL)
)`

const freezeReviewCanRelease = `s.state='needs_review' AND s.last_error_code='final_facts_missing'
	AND NOT ` + freezeReviewHasBilling + ` AND NOT ` + freezeReviewVideoBlocked

const freezeReviewGroupID = `COALESCE(video.group_id,s.request_group_id,
	(s.snapshot->'Usage'->>'GroupID')::bigint, usage.group_id, sub.group_id)`

const freezeReviewRelated = `
	LEFT JOIN LATERAL (
		SELECT v.owner_name,v.group_id,v.group_name,v.account_id
		FROM video_tasks v
		WHERE v.billing_id=s.request_id AND v.api_key_id=s.api_key_id AND v.user_id=s.user_id
		ORDER BY (v.task_key IS NOT NULL) DESC,v.id DESC LIMIT 1
	) video ON TRUE
	LEFT JOIN usage_logs usage ON usage.request_id=s.request_id AND usage.api_key_id=s.api_key_id AND usage.user_id=s.user_id
	LEFT JOIN user_subscriptions sub ON sub.id=s.reserved_subscription_id
	LEFT JOIN groups g ON g.id=` + freezeReviewGroupID

const freezeReviewFilters = ` WHERE ` + freezeReviewVisible + `
	AND ($1::text='' OR strpos(lower(COALESCE(u.email,'')),lower($1))>0
		OR strpos(lower(COALESCE(u.username,'')),lower($1))>0
		OR strpos(lower(COALESCE(video.owner_name,'')),lower($1))>0 OR s.user_id::text=$1)
	AND ($2::bigint IS NULL OR ` + freezeReviewGroupID + `=$2)
	AND ($3::timestamptz IS NULL OR s.created_at >= $3)
	AND ($4::timestamptz IS NULL OR s.created_at < $4)
	AND ($5::text='' OR s.state=$5)`

func (r *usageBillingRepository) ListFreezeReview(ctx context.Context, filter service.FreezeReviewFilter) ([]service.FreezeReviewRecord, int64, error) {
	states := map[string]string{
		service.FreezeReviewPending: "needs_review", service.FreezeReviewReleasing: "release_pending", service.FreezeReviewReleased: "released",
	}
	args := []any{filter.User, filter.GroupID, filter.From, filter.To, states[filter.Status]}
	const from = ` FROM usage_settlements s LEFT JOIN users u ON u.id=s.user_id` + freezeReviewRelated
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var total int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*)`+from+freezeReviewFilters, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	const accountID = `COALESCE(NULLIF(video.account_id,0),
		NULLIF((s.snapshot->'Command'->>'AccountID')::bigint,0),usage.account_id,s.upstream_account_id)`
	rows, err := tx.QueryContext(ctx, `SELECT s.id,s.request_id,s.api_key_id,s.user_id,COALESCE(u.email,''),
		COALESCE(NULLIF(u.username,''),video.owner_name,''),s.reserved_amount::text,s.created_at,
		`+freezeReviewGroupID+`,COALESCE(NULLIF(video.group_name,''),g.name,''),
		`+accountID+`,COALESCE(a.name,''),
		CASE s.state WHEN 'needs_review' THEN 'pending' WHEN 'release_pending' THEN 'releasing' ELSE 'released' END,
		CASE WHEN s.state<>'needs_review' THEN ''
			WHEN `+freezeReviewHasBilling+` OR s.last_error_code='facts_conflict' THEN 'billing_evidence'
			WHEN `+freezeReviewVideoBlocked+` THEN 'video_task'
			ELSE COALESCE(s.last_error_code,'') END,
		COALESCE(`+freezeReviewCanRelease+`,false),s.manual_release_by,
		COALESCE(NULLIF(actor.email,''),actor.username,''),COALESCE(s.manual_release_reason,''),
		s.manual_released_at`+
		from+` LEFT JOIN accounts a ON a.id=`+accountID+` LEFT JOIN users actor ON actor.id=s.manual_release_by`+
		freezeReviewFilters+` ORDER BY s.created_at DESC,s.id DESC LIMIT $6 OFFSET $7`, append(args, filter.Limit, filter.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	records := make([]service.FreezeReviewRecord, 0)
	for rows.Next() {
		var record service.FreezeReviewRecord
		if err := rows.Scan(&record.ID, &record.RequestID, &record.APIKeyID, &record.UserID, &record.UserEmail, &record.Username,
			&record.Amount, &record.RequestedAt, &record.GroupID, &record.GroupName, &record.AccountID,
			&record.AccountName, &record.Status, &record.Reason, &record.CanRelease, &record.ReleasedBy,
			&record.Releaser, &record.ReleaseReason, &record.ReleasedAt); err != nil {
			return nil, 0, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return records, total, tx.Commit()
}

func (r *usageBillingRepository) FreezeReviewGroups(ctx context.Context) ([]service.FreezeReviewGroup, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT group_id,max(group_name) FROM (
		SELECT `+freezeReviewGroupID+` AS group_id, COALESCE(g.name,NULLIF(video.group_name,''),'') AS group_name
		FROM usage_settlements s`+freezeReviewRelated+` WHERE `+freezeReviewVisible+`
	) matched WHERE group_id IS NOT NULL GROUP BY group_id ORDER BY lower(max(group_name)), group_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	groups := make([]service.FreezeReviewGroup, 0)
	for rows.Next() {
		var group service.FreezeReviewGroup
		if err := rows.Scan(&group.ID, &group.Name); err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, rows.Err()
}

func (r *usageBillingRepository) FindFreezeReviewRef(ctx context.Context, id int64) (service.UsageSettlementRef, error) {
	var ref service.UsageSettlementRef
	err := r.db.QueryRowContext(ctx, `SELECT s.request_id,s.api_key_id FROM usage_settlements s WHERE s.id=$1 AND `+
		freezeReviewVisible, id).Scan(&ref.RequestID, &ref.APIKeyID)
	if errors.Is(err, sql.ErrNoRows) {
		err = service.ErrFreezeReviewNotFound
	}
	return ref, err
}

func (r *usageBillingRepository) ReleaseFreezeReview(ctx context.Context, ref service.UsageSettlementRef, actor int64, reason string) error {
	err := r.releaseImageSettlement(ctx, ref, actor, reason)
	if errors.Is(err, service.ErrUsageSettlementConflict) || errors.Is(err, sql.ErrNoRows) {
		return service.ErrFreezeReviewLocked
	}
	return err
}

func recordFreezeReviewRelease(ctx context.Context, tx *sql.Tx, ref service.UsageSettlementRef, actor int64, reason string) error {
	var recordedAt time.Time
	err := tx.QueryRowContext(ctx, `UPDATE usage_settlements s SET state='release_pending',
		freeze_review_at=COALESCE(s.freeze_review_at,now()),manual_release_by=$3,manual_release_reason=$4
		WHERE s.request_id=$1 AND s.api_key_id=$2 AND s.reserved_amount>0 AND `+freezeReviewCanRelease+
		` RETURNING s.freeze_review_at`, ref.RequestID, ref.APIKeyID, actor, reason).Scan(&recordedAt)
	return err
}
