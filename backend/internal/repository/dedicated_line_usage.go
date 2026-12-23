package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// No user-visible batch exists until all its rows have been validated and copied.
func (r *dedicatedLineRepository) PublishUsage(ctx context.Context, l *service.DedicatedLine, adminID int64, data *service.LineUsageImport) (*service.LineUsageBatch, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	b := data.LineUsageBatch
	b.LineID, b.LineName = l.ID, l.Name
	err = tx.QueryRowContext(ctx, `INSERT INTO dedicated_line_usage_batches
 (line_id,key_digest,token_name,period_start,period_end,record_count,imported_by)
 SELECT id,key_digest,$5,$6,$7,$8,$9 FROM dedicated_lines
 WHERE id=$1 AND user_id=$2 AND revision=$3 AND key_digest=$4 AND enabled
 FOR UPDATE RETURNING id,imported_at`, l.ID, l.UserID, l.Revision, l.KeyDigest, b.TokenName, b.Start, b.End, len(data.Records), adminID).Scan(&b.ID, &b.ImportedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrLineChanged
	}
	if err != nil {
		return nil, err
	}
	if err = copyLineUsage(ctx, tx, b.ID, l.ID, data.Records); err != nil {
		if isUniqueConstraintViolation(err) {
			return nil, service.ErrLineUsageDuplicate
		}
		return nil, err
	}
	if l.BillsFromRecords() {
		if err = publishRecordBills(ctx, tx, l, b.ID, data.BillingPeriods); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &b, nil
}

func copyLineUsage(ctx context.Context, tx *sql.Tx, id, lineID int64, records []service.LineUsageRecord) error {
	stmt, err := tx.PrepareContext(ctx, pq.CopyIn("dedicated_line_usage_records", "batch_id", "line_id", "request_id", "used_at", "usage_type", "group_name", "model", "stream", "input_tokens", "output_tokens", "cache_read", "cache_write", "duration", "client_ip", "details"))
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, v := range records {
		if _, err = stmt.ExecContext(ctx, id, lineID, v.RequestID, v.UsedAt, v.Type, v.Group, v.Model, v.Stream, v.InputTokens, v.OutputTokens, v.CacheRead, v.CacheWrite, v.Duration, v.IP, v.Details); err != nil {
			return err
		}
	}
	_, err = stmt.ExecContext(ctx)
	return err
}

// Always scope both reads to the authenticated owner's currently enabled key.
// A new key on the same user must not inherit the previous key's history.
const lineUsageScope = ` FROM dedicated_line_usage_batches b
 JOIN dedicated_lines l ON l.id=b.line_id AND l.key_digest=b.key_digest
 JOIN users u ON u.id=l.user_id
 WHERE l.user_id=$1 AND l.enabled AND u.deleted_at IS NULL AND u.status='active'`

func (r *dedicatedLineRepository) UsageBatches(ctx context.Context, userID int64) ([]service.LineUsageBatch, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT b.id,b.line_id,l.name,b.token_name,to_char(b.period_start,'YYYY-MM-DD HH24:MI:SS'),
 to_char(b.period_end,'YYYY-MM-DD HH24:MI:SS'),b.record_count,b.imported_at`+lineUsageScope+`
 ORDER BY b.period_end DESC,b.id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]service.LineUsageBatch, 0)
	for rows.Next() {
		var b service.LineUsageBatch
		if err = rows.Scan(&b.ID, &b.LineID, &b.LineName, &b.TokenName, &b.Start, &b.End, &b.Count, &b.ImportedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (r *dedicatedLineRepository) UsageRecords(ctx context.Context, userID, batchID int64, page, size int) ([]service.LineUsageRecord, int64, error) {
	// LEFT JOIN keeps the count available even for a page past the end, while
	// an inaccessible batch produces no row at all.
	rows, err := r.db.QueryContext(ctx, `WITH owned AS (SELECT b.id,b.record_count`+lineUsageScope+` AND b.id=$2)
 SELECT o.record_count,COALESCE(to_char(r.used_at,'YYYY-MM-DD HH24:MI:SS'),''),COALESCE(r.usage_type,''),
 COALESCE(r.group_name,''),COALESCE(r.model,''),COALESCE(r.stream,false),COALESCE(r.input_tokens,0),
 COALESCE(r.output_tokens,0),COALESCE(r.cache_read,0),COALESCE(r.cache_write,0),
 COALESCE(r.duration,''),COALESCE(r.client_ip,''),COALESCE(r.request_id,''),COALESCE(r.details,'')
 FROM owned o LEFT JOIN LATERAL (SELECT * FROM dedicated_line_usage_records
 WHERE batch_id=o.id ORDER BY used_at DESC,request_id DESC LIMIT $3 OFFSET $4) r ON TRUE
 ORDER BY r.used_at DESC,r.request_id DESC`, userID, batchID, size, (page-1)*size)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]service.LineUsageRecord, 0)
	var total int64
	for rows.Next() {
		var v service.LineUsageRecord
		if err = rows.Scan(&total, &v.UsedAt, &v.Type, &v.Group, &v.Model, &v.Stream, &v.InputTokens, &v.OutputTokens, &v.CacheRead, &v.CacheWrite, &v.Duration, &v.IP, &v.RequestID, &v.Details); err != nil {
			return nil, 0, err
		}
		if v.RequestID != "" {
			out = append(out, v)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return nil, 0, service.ErrLineUsageMissing
	}
	return out, total, nil
}
