package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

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
	// Keep one connection, give competing work priority, and never wait
	// indefinitely on a billing/configuration lock.
	if _, err = tx.ExecContext(ctx, "SET LOCAL lock_timeout = '3s'; SET LOCAL max_parallel_workers_per_gather = 0"); err != nil {
		return nil, err
	}
	b := data.LineUsageBatch
	b.LineID, b.LineName = l.ID, l.Name
	err = tx.QueryRowContext(ctx, `INSERT INTO dedicated_line_usage_batches
 (line_id,key_digest,token_name,period_start,period_end,record_count,imported_by)
 SELECT id,key_digest,$5,$6,$7,$8,$9 FROM dedicated_lines
 WHERE id=$1 AND user_id=$2 AND revision=$3 AND key_digest=$4 AND enabled
 RETURNING id,imported_at`, l.ID, l.UserID, l.Revision, l.KeyDigest, b.TokenName, b.Start, b.End, b.Count, adminID).Scan(&b.ID, &b.ImportedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrLineChanged
	}
	if err != nil {
		return nil, err
	}
	if err = copyLineUsage(ctx, tx, b.ID, l.ID, data); err != nil {
		if isUniqueConstraintViolation(err) {
			return nil, service.ErrLineUsageDuplicate
		}
		return nil, err
	}
	// The FK holds only KEY SHARE during COPY. Recheck the binding under
	// a conflicting writer lock just before billing and atomic publication.
	var current int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM dedicated_lines
 WHERE id=$1 AND user_id=$2 AND revision=$3 AND key_digest=$4 AND enabled
 FOR NO KEY UPDATE`, l.ID, l.UserID, l.Revision, l.KeyDigest).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrLineChanged
	}
	if err != nil {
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

func copyLineUsage(ctx context.Context, tx *sql.Tx, id, lineID int64, data *service.LineUsageImport) error {
	// Flush FK triggers after each small COPY. Keep a single transaction so
	// any duplicate (even in the last block) rolls back rows and bills.
	const block = 4096
	query := pq.CopyIn("dedicated_line_usage_records", "batch_id", "line_id", "request_id", "used_at", "usage_type", "group_name", "model", "stream", "input_tokens", "output_tokens", "cache_read", "cache_write", "duration", "client_ip", "details")
	var stmt *sql.Stmt
	defer func() {
		if stmt != nil {
			_ = stmt.Close()
		}
	}()
	var written int
	var next time.Time
	return data.ForEachRecord(ctx, func(v service.LineUsageRecord) error {
		if stmt == nil {
			// At most 10 blocks per second, with no catch-up burst after slow I/O.
			if delay := time.Until(next); delay > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(delay):
				}
			}
			next = time.Now().Add(100 * time.Millisecond)
			var err error
			stmt, err = tx.PrepareContext(ctx, query)
			if err != nil {
				return err
			}
		}
		if _, err := stmt.ExecContext(ctx, id, lineID, v.RequestID, v.UsedAt, v.Type, v.Group, v.Model, v.Stream, v.InputTokens, v.OutputTokens, v.CacheRead, v.CacheWrite, v.Duration, v.IP, v.Details); err != nil {
			return err
		}
		written++
		if written%block == 0 || written == data.Count {
			if _, err := stmt.ExecContext(ctx); err != nil {
				return err
			}
			if err := stmt.Close(); err != nil {
				return err
			}
			stmt = nil
		}
		return nil
	})
}

// Export ranges can have gaps. used_at already stores the UTC+8 wall time.
func (r *dedicatedLineRepository) AdminUsageDates(ctx context.Context, userID, lineID, revision int64) ([]string, error) {
	var dates []string
	err := r.db.QueryRowContext(ctx, `SELECT ARRAY(
 SELECT to_char(MIN(r.used_at),'YYYY-MM-DD HH24:MI:SS') ||
   CASE WHEN MIN(r.used_at) = MAX(r.used_at) THEN ''
        ELSE ' – ' || to_char(MAX(r.used_at),'HH24:MI:SS') END
 FROM dedicated_line_usage_batches b JOIN dedicated_line_usage_records r ON r.batch_id=b.id
 WHERE b.line_id=l.id AND b.key_digest=l.key_digest
 GROUP BY r.used_at::date ORDER BY r.used_at::date DESC
)
 FROM dedicated_lines l JOIN users u ON u.id=l.user_id AND u.deleted_at IS NULL
 WHERE l.user_id=$1 AND l.id=$2 AND l.revision=$3 AND l.enabled`, userID, lineID, revision).Scan(pq.Array(&dates))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrLineChanged
	}
	return dates, err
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
