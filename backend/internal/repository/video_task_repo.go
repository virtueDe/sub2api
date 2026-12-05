package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type videoTaskRepository struct {
	db *sql.DB
}

func NewVideoTaskRepository(db *sql.DB) service.VideoTaskRepository {
	return &videoTaskRepository{db: db}
}

func (r *videoTaskRepository) Create(ctx context.Context, task *service.VideoTask) (int64, error) {
	detail, err := json.Marshal(task.Detail)
	if err != nil {
		return 0, err
	}
	var id int64
	err = r.db.QueryRowContext(ctx, `INSERT INTO video_tasks
		(user_id,owner_name,api_key_id,account_id,group_id,group_name,subscription_id,model,platform,task_id,submitted_at,estimated_cost,detail,billing_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb,NULLIF($14,'')) RETURNING id`,
		task.UserID, task.Owner, task.APIKeyID, task.AccountID, task.GroupID, task.GroupName, task.SubscriptionID,
		task.Model, task.Platform, task.TaskID, task.SubmittedAt, task.EstimatedCost, string(detail), task.BillingID).Scan(&id)
	return id, err
}

func (r *videoTaskRepository) Accept(ctx context.Context, task *service.VideoTask) error {
	snapshot, err := json.Marshal(task.Snapshot)
	if err != nil {
		return err
	}
	detail, err := json.Marshal(task.Detail)
	if err != nil {
		return err
	}
	var acceptedID int64
	err = r.db.QueryRowContext(ctx, `UPDATE video_tasks SET task_id=$2, task_key=$3, billing_id=$4,
		billing_snapshot=$5::jsonb, status=COALESCE(NULLIF($6,''),'in_progress'), progress=$7,
		finished_at=GREATEST($8::timestamptz,CASE WHEN $8 IS NOT NULL THEN submitted_at END),
		detail=$9::jsonb, next_poll_at=now()+interval '5 seconds' WHERE id=$1 AND task_key IS NULL
		RETURNING id`, task.ID, task.TaskID, task.TaskKey, task.BillingID, string(snapshot), task.Status,
		task.Progress, task.FinishedAt, string(detail)).Scan(&acceptedID)
	if errors.Is(err, sql.ErrNoRows) {
		// A retry after an ambiguous commit must leave the existing observation and poll schedule intact.
		err = r.db.QueryRowContext(ctx, `SELECT id FROM video_tasks WHERE id=$1 AND task_key=$2`, task.ID, task.TaskKey).Scan(&acceptedID)
	}
	return err
}

func (r *videoTaskRepository) UpdateDispatch(ctx context.Context, task *service.VideoTask) error {
	detail, err := json.Marshal(task.Detail)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `UPDATE video_tasks SET account_id=$2,platform=$3,detail=$4::jsonb
		WHERE id=$1 AND task_key IS NULL`, task.ID, task.AccountID, task.Platform, string(detail))
	return err
}

func (r *videoTaskRepository) Observe(ctx context.Context, id int64, observation service.VideoTaskObservation) (string, error) {
	urls, err := json.Marshal(observation.ResultURLs)
	if err != nil {
		return "", err
	}
	var status string
	err = r.db.QueryRowContext(ctx, `UPDATE video_tasks SET
			status=COALESCE(NULLIF($2,''),status),
			progress=GREATEST(progress,$3::smallint),
			finished_at=COALESCE(finished_at,CASE WHEN $4::timestamptz IS NOT NULL THEN GREATEST($4,submitted_at) END),
			detail=CASE
				WHEN detail IS NULL THEN NULL
				WHEN $5::jsonb <> 'null'::jsonb AND ($2='succeeded' OR (status='succeeded' AND $2=''))
					AND ($8::boolean OR detail->'stored_result' IS DISTINCT FROM 'true'::jsonb)
					THEN detail || jsonb_build_object('results',$5::jsonb,'stored_result',$8::boolean)
				WHEN $6::text<>'' AND $2='failed' THEN jsonb_set(detail,'{failure}',to_jsonb($6::text))
				ELSE detail END
			WHERE id=$1 AND (status='in_progress' OR status=$2 OR (status='succeeded' AND $2=''))
			AND NOT (task_key IS NOT NULL AND $7::boolean) RETURNING status`, id, observation.Status,
		observation.Progress, observation.FinishedAt, string(urls), observation.Failure,
		observation.UnconfirmedSubmission, observation.StoredResult).Scan(&status)
	// Read the current status in a new statement after a concurrent terminal update.
	if errors.Is(err, sql.ErrNoRows) {
		err = r.db.QueryRowContext(ctx, `SELECT status FROM video_tasks WHERE id=$1`, id).Scan(&status)
	}
	return status, err
}

const videoTaskColumns = `v.id,v.user_id,v.owner_name,v.api_key_id,v.account_id,v.group_id,v.group_name,
	v.subscription_id,v.model,v.platform,v.task_id,COALESCE(v.task_key,''),COALESCE(v.billing_id,''),
	v.status,v.progress,v.submitted_at,v.finished_at,v.estimated_cost,v.actual_cost`

const videoTaskDetailRetained = `v.submitted_at > now()-interval '30 days'`

type videoTaskScanner interface {
	Scan(...any) error
}

func scanVideoTask(row videoTaskScanner) (*service.VideoTask, error) {
	var result service.VideoTask
	var detail, snapshot []byte
	var hasRetainedDetail bool
	err := row.Scan(&result.ID, &result.UserID, &result.Owner, &result.APIKeyID, &result.AccountID,
		&result.GroupID, &result.GroupName, &result.SubscriptionID, &result.Model, &result.Platform,
		&result.TaskID, &result.TaskKey, &result.BillingID, &result.Status, &result.Progress,
		&result.SubmittedAt, &result.FinishedAt, &result.EstimatedCost, &result.ActualCost, &detail, &snapshot,
		&result.PollLeaseUntil, &hasRetainedDetail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(detail) > 0 {
		if err := json.Unmarshal(detail, &result.Detail); err != nil {
			return nil, err
		}
	}
	if len(snapshot) > 0 {
		if err := json.Unmarshal(snapshot, &result.Snapshot); err != nil {
			return nil, err
		}
	}
	_, result.CanDownload = result.DownloadEndpoint(hasRetainedDetail || result.Detail != nil)
	return &result, nil
}

func (r *videoTaskRepository) Find(ctx context.Context, id int64, userID *int64) (*service.VideoTask, error) {
	return scanVideoTask(r.db.QueryRowContext(ctx, `SELECT `+videoTaskColumns+
		`,CASE WHEN `+videoTaskDetailRetained+` THEN detail END,NULL::jsonb,NULL::timestamptz,false
		FROM video_tasks v WHERE id=$1 AND ($2::bigint IS NULL OR v.user_id=$2)`, id, userID))
}

func (r *videoTaskRepository) FindByKey(ctx context.Context, userID, keyID int64, key string) (*service.VideoTask, error) {
	return scanVideoTask(r.db.QueryRowContext(ctx, `SELECT `+videoTaskColumns+
		`,NULL::jsonb,billing_snapshot,NULL::timestamptz,false FROM video_tasks v WHERE user_id=$1 AND api_key_id=$2 AND task_key=$3`,
		userID, keyID, key))
}

func (r *videoTaskRepository) List(ctx context.Context, filter service.VideoTaskFilter) ([]service.VideoTask, int64, error) {
	var where []string
	var args []any
	add := func(column, op string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf("%s %s $%d", column, op, len(args)))
	}
	if filter.UserID != nil {
		add("user_id", "=", *filter.UserID)
	}
	if filter.UserEmail != "" {
		args = append(args, "%"+escapeLikePattern(filter.UserEmail)+"%")
		where = append(where, fmt.Sprintf(`EXISTS (SELECT 1 FROM users u WHERE u.id=v.user_id AND u.email ILIKE $%d)`, len(args)))
	}
	if filter.GroupID != nil {
		add("group_id", "=", *filter.GroupID)
	}
	if filter.Model != "" {
		add("model", "=", filter.Model)
	}
	if filter.TaskID != "" {
		add("task_id", "=", filter.TaskID)
	}
	if filter.Status != "" {
		add("status", "=", filter.Status)
	}
	if filter.From != nil {
		add("submitted_at", ">=", *filter.From)
	}
	if filter.To != nil {
		add("submitted_at", "<", *filter.To)
	}
	condition := ""
	if len(where) > 0 {
		condition = " WHERE " + strings.Join(where, " AND ")
	}
	var total int64
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM video_tasks v`+condition, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	pagination := fmt.Sprintf(" ORDER BY submitted_at DESC,id DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, filter.Limit, filter.Offset)
	rows, err := r.db.QueryContext(ctx, `SELECT `+videoTaskColumns+
		`,NULL::jsonb,NULL::jsonb,NULL::timestamptz,
		CASE WHEN `+videoTaskDetailRetained+` AND v.detail <> 'null'::jsonb THEN true ELSE false END
		FROM video_tasks v`+condition+pagination, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	result := make([]service.VideoTask, 0)
	for rows.Next() {
		task, err := scanVideoTask(rows)
		if err != nil {
			return nil, 0, err
		}
		result = append(result, *task)
	}
	return result, total, rows.Err()
}

func (r *videoTaskRepository) Options(ctx context.Context, userID *int64) (service.VideoTaskOptions, error) {
	out := service.VideoTaskOptions{Models: []string{}, Groups: []service.VideoTaskGroup{}}
	models, err := r.db.QueryContext(ctx, `SELECT DISTINCT model FROM video_tasks
		WHERE model<>'' AND ($1::bigint IS NULL OR user_id=$1) ORDER BY model`, userID)
	if err != nil {
		return out, err
	}
	for models.Next() {
		var model string
		if err := models.Scan(&model); err != nil {
			_ = models.Close()
			return out, err
		}
		out.Models = append(out.Models, model)
	}
	if err := models.Err(); err != nil {
		return out, err
	}
	groups, err := r.db.QueryContext(ctx, `SELECT group_id,max(group_name) AS name FROM video_tasks
		WHERE group_id IS NOT NULL AND ($1::bigint IS NULL OR user_id=$1) GROUP BY group_id ORDER BY name,group_id`, userID)
	if err != nil {
		return out, err
	}
	defer func() { _ = groups.Close() }()
	for groups.Next() {
		var group service.VideoTaskGroup
		if err := groups.Scan(&group.ID, &group.Name); err != nil {
			return out, err
		}
		out.Groups = append(out.Groups, group)
	}
	return out, groups.Err()
}

func (r *videoTaskRepository) ClaimPoll(ctx context.Context) (*service.VideoTask, error) {
	return scanVideoTask(r.db.QueryRowContext(ctx, `WITH due AS (
		SELECT id FROM video_tasks WHERE next_poll_at<=now()
		ORDER BY next_poll_at,id LIMIT 1 FOR UPDATE SKIP LOCKED)
		UPDATE video_tasks v SET next_poll_at=now()+interval '2 minutes' FROM due WHERE v.id=due.id
		RETURNING `+videoTaskColumns+`,NULL::jsonb,v.billing_snapshot,v.next_poll_at,false`))
}

func (r *videoTaskRepository) EndPoll(ctx context.Context, task *service.VideoTask, finished bool, cost *float64, retryAfter time.Duration) error {
	_, err := r.db.ExecContext(ctx, `UPDATE video_tasks SET actual_cost=COALESCE(actual_cost,$3::numeric),
		next_poll_at=CASE WHEN $2 THEN NULL ELSE now()+make_interval(secs=>$4) END
		WHERE id=$1 AND next_poll_at=$5 AND next_poll_at>now()`, task.ID, finished, cost, retryAfter.Seconds(), task.PollLeaseUntil)
	return err
}

func (r *videoTaskRepository) PruneDetails(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `UPDATE video_tasks SET status='failed',finished_at=now(),
		detail=CASE WHEN detail IS NULL THEN NULL ELSE jsonb_set(detail,'{failure}',to_jsonb('Upstream submission could not be confirmed'::text)) END
		WHERE id IN (SELECT id FROM video_tasks WHERE task_key IS NULL AND status='in_progress'
		AND submitted_at<=now()-interval '1 hour' ORDER BY submitted_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `UPDATE video_tasks SET detail=NULL WHERE id IN
		(SELECT id FROM video_tasks WHERE detail IS NOT NULL AND submitted_at <= now()-interval '30 days'
		ORDER BY submitted_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	return err
}
