package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
)

type dedicatedLineRepository struct{ db *sql.DB }

func NewDedicatedLineRepository(db *sql.DB) service.DedicatedLineRepository {
	return &dedicatedLineRepository{db: db}
}

func (r *dedicatedLineRepository) Get(ctx context.Context, userID int64) (*service.DedicatedLine, error) {
	l := &service.DedicatedLine{UserID: userID}
	var t service.LineTransfer
	err := r.db.QueryRowContext(ctx, `SELECT l.id,l.name,l.endpoint,l.encrypted_key,l.key_digest,l.key_tail,
 l.cost_price,l.sale_price,l.revision,l.enabled,l.checked_at,l.query_failed,l.exhausted_at,
 COALESCE(l.granted,0),COALESCE(l.used,0),COALESCE(l.available,0),l.unlimited,u.balance,
 COALESCE(t.id,0),COALESCE(t.status,''),COALESCE(t.amount,0),COALESCE(t.created_at,l.updated_at),t.processed_at
 FROM dedicated_lines l JOIN users u ON u.id=l.user_id AND u.deleted_at IS NULL
 LEFT JOIN LATERAL (SELECT id,status,amount,created_at,processed_at FROM dedicated_line_transfers
 WHERE line_id=l.id ORDER BY id DESC LIMIT 1) t ON TRUE
	WHERE l.user_id=$1`, userID).Scan(&l.ID, &l.Name, &l.Endpoint, &l.EncryptedKey, &l.KeyDigest, &l.KeyTail,
		&l.Cost, &l.Sale, &l.Revision, &l.Enabled, &l.CheckedAt, &l.Failed, &l.ExhaustedAt,
		&l.Quota.Granted, &l.Quota.Used, &l.Quota.Available, &l.Quota.Unlimited, &l.Balance,
		&t.ID, &t.Status, &t.Amount, &t.CreatedAt, &t.ProcessedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if t.ID != 0 {
		l.Latest = &t
	}
	return l, nil
}

func lineAffected(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return service.ErrLineChanged
	}
	return nil
}

func (r *dedicatedLineRepository) Save(ctx context.Context, l *service.DedicatedLine) error {
	q := l.Quota
	args := []any{l.UserID, l.Name, l.Endpoint, l.EncryptedKey, l.KeyDigest, l.KeyTail, l.Cost, l.Sale, q.Granted, q.Used, q.Available, q.Unlimited}
	var result sql.Result
	var err error
	if l.Revision == 0 {
		result, err = r.db.ExecContext(ctx, `INSERT INTO dedicated_lines
  (user_id,name,endpoint,encrypted_key,key_digest,key_tail,model,cost_price,sale_price,granted,used,available,unlimited,checked_at,attempted_at,exhausted_at)
  SELECT id,$2,$3,$4,$5,$6,'',$7,$8,$9,$10,$11,$12,NOW(),NOW(),CASE WHEN $11::bigint=0 AND NOT $12::boolean THEN NOW() END
  FROM users WHERE id=$1 AND deleted_at IS NULL ON CONFLICT (user_id) DO NOTHING`, args...)
	} else {
		result, err = r.db.ExecContext(ctx, `UPDATE dedicated_lines SET
  name=$2,endpoint=$3,encrypted_key=$4,key_digest=$5::varchar,key_tail=$6,cost_price=$7,sale_price=$8,
  granted=$9,used=$10,available=$11,unlimited=$12,enabled=true,revision=revision+1,
  checked_at=NOW(),attempted_at=NOW(),updated_at=NOW(),query_failed=false,
  exhausted_at=CASE WHEN $11::bigint=0 AND NOT $12::boolean THEN COALESCE(CASE WHEN key_digest=$5 THEN exhausted_at END,NOW()) END,
  alert_claimed_at=CASE WHEN $11=0 AND NOT $12 AND key_digest=$5 THEN alert_claimed_at END,
  alerted_at=CASE WHEN $11=0 AND NOT $12 AND key_digest=$5 THEN alerted_at END
  WHERE user_id=$1 AND revision=$13 AND NOT EXISTS
  (SELECT 1 FROM dedicated_line_transfers WHERE user_id=$1 AND status='pending')`, append(args, l.Revision)...)
	}
	if isUniqueConstraintViolation(err) {
		return service.ErrLineDuplicate
	}
	return lineAffected(result, err)
}

func (r *dedicatedLineRepository) Disable(ctx context.Context, userID, revision int64) error {
	return lineAffected(r.db.ExecContext(ctx, `UPDATE dedicated_lines SET enabled=false,revision=revision+1,updated_at=NOW()
  WHERE user_id=$1 AND revision=$2 AND enabled AND NOT EXISTS
  (SELECT 1 FROM dedicated_line_transfers WHERE user_id=$1 AND status='pending')`, userID, revision))
}

func (r *dedicatedLineRepository) Due(ctx context.Context) ([]int64, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT l.user_id FROM dedicated_lines l JOIN users u ON u.id=l.user_id
 WHERE l.enabled AND u.deleted_at IS NULL AND u.status='active'
 AND (l.attempted_at IS NULL OR l.attempted_at < NOW()-interval '30 seconds'
 OR (l.exhausted_at IS NOT NULL AND l.alerted_at IS NULL)) ORDER BY l.attempted_at NULLS FIRST`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func lineClaim(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (r *dedicatedLineRepository) ClaimCheck(ctx context.Context, l *service.DedicatedLine) (bool, error) {
	return lineClaim(r.db.ExecContext(ctx, `UPDATE dedicated_lines SET attempted_at=NOW()
 WHERE id=$1 AND revision=$2 AND enabled AND (attempted_at IS NULL OR attempted_at<NOW()-interval '30 seconds')`, l.ID, l.Revision))
}

func (r *dedicatedLineRepository) RecordCheck(ctx context.Context, l *service.DedicatedLine, q *service.LineQuota) error {
	if q == nil {
		_, err := r.db.ExecContext(ctx, `UPDATE dedicated_lines SET query_failed=true WHERE id=$1 AND revision=$2 AND enabled`, l.ID, l.Revision)
		return err
	}
	_, err := r.db.ExecContext(ctx, `UPDATE dedicated_lines SET checked_at=NOW(),query_failed=false,
 granted=$3,used=$4,available=$5,unlimited=$6,
 exhausted_at=CASE WHEN $5::bigint=0 AND NOT $6::boolean THEN COALESCE(exhausted_at,NOW()) END,
 alert_claimed_at=CASE WHEN $5=0 AND NOT $6 THEN alert_claimed_at END,
 alerted_at=CASE WHEN $5=0 AND NOT $6 THEN alerted_at END
 WHERE id=$1 AND revision=$2 AND enabled`, l.ID, l.Revision, q.Granted, q.Used, q.Available, q.Unlimited)
	return err
}

func (r *dedicatedLineRepository) ClaimAlert(ctx context.Context, l *service.DedicatedLine) (bool, error) {
	return lineClaim(r.db.ExecContext(ctx, `UPDATE dedicated_lines SET alert_claimed_at=NOW()
 WHERE id=$1 AND revision=$2 AND enabled AND exhausted_at=$3 AND alerted_at IS NULL
 AND (alert_claimed_at IS NULL OR alert_claimed_at<NOW()-interval '5 minutes')`, l.ID, l.Revision, l.ExhaustedAt))
}

func (r *dedicatedLineRepository) MarkAlerted(ctx context.Context, l *service.DedicatedLine) error {
	_, err := r.db.ExecContext(ctx, `UPDATE dedicated_lines SET alerted_at=NOW() WHERE id=$1 AND exhausted_at=$2`, l.ID, l.ExhaustedAt)
	return err
}

// The submitted amount is only an optimistic check. Always move the exact
// database balance under the same payer lock as usage billing.
func (r *dedicatedLineRepository) Freeze(ctx context.Context, userID, revision int64, expected decimal.Decimal) error {
	tx, closeTx, err := beginPayerBillingTransaction(ctx, r.db, userID, true)
	if err != nil {
		return err
	}
	defer closeTx()
	var amount decimal.Decimal
	err = tx.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1 AND status='active' AND deleted_at IS NULL FOR NO KEY UPDATE`, userID).Scan(&amount)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrLineUnavailable
	}
	if err != nil {
		return err
	}
	if !amount.IsPositive() || !amount.Equal(expected) {
		return service.ErrLineChanged
	}
	var lineID int64
	var tail string
	var units decimal.Decimal
	err = tx.QueryRowContext(ctx, `UPDATE dedicated_lines SET revision=revision+1
 WHERE user_id=$1 AND enabled AND revision=$2
 RETURNING id,key_tail,ROUND($3::numeric * cost_price * $4::numeric / sale_price)`, userID, revision, amount, service.DedicatedLineUnitsPerDollar).Scan(&lineID, &tail, &units)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrLineChanged
	}
	if err != nil {
		return err
	}
	if !units.IsPositive() || !units.BigInt().IsInt64() {
		return service.ErrLineChanged
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO dedicated_line_transfers (line_id,user_id,amount,cost_units,key_tail)
 VALUES ($1,$2,$3,$4,$5)`, lineID, userID, amount, units.IntPart(), tail)
	if isUniqueConstraintViolation(err) {
		return service.ErrLinePending
	}
	if err != nil {
		return err
	}
	if err = lineAffected(tx.ExecContext(ctx, `UPDATE users SET frozen_balance=frozen_balance+balance,balance=0,updated_at=NOW() WHERE id=$1`, userID)); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *dedicatedLineRepository) DueTransferNotifications(ctx context.Context) ([]service.LineTransfer, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT t.id,t.user_id,u.email,l.name,t.key_tail,t.amount,t.cost_units,t.status,t.created_at
 FROM dedicated_line_transfers t JOIN users u ON u.id=t.user_id JOIN dedicated_lines l ON l.id=t.line_id
 WHERE t.status='pending' AND t.admin_notified_at IS NULL
 AND (t.admin_notification_claimed_at IS NULL OR t.admin_notification_claimed_at<NOW()-interval '5 minutes')
 ORDER BY t.id LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := make([]service.LineTransfer, 0)
	for rows.Next() {
		var transfer service.LineTransfer
		if err = rows.Scan(&transfer.ID, &transfer.UserID, &transfer.Email, &transfer.Name, &transfer.KeyTail, &transfer.Amount, &transfer.CostUnits, &transfer.Status, &transfer.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, transfer)
	}
	return result, rows.Err()
}

func (r *dedicatedLineRepository) ClaimTransferNotification(ctx context.Context, id int64) (bool, error) {
	result, err := r.db.ExecContext(ctx, `UPDATE dedicated_line_transfers
 SET admin_notification_claimed_at=NOW()
 WHERE id=$1 AND status='pending' AND admin_notified_at IS NULL
 AND (admin_notification_claimed_at IS NULL OR admin_notification_claimed_at<NOW()-interval '5 minutes')`, id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (r *dedicatedLineRepository) MarkTransferNotified(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE dedicated_line_transfers SET admin_notified_at=NOW()
 WHERE id=$1 AND status='pending'`, id)
	return err
}

func (r *dedicatedLineRepository) Resolve(ctx context.Context, id, adminID int64, complete bool) (int64, error) {
	var userID int64
	err := r.db.QueryRowContext(ctx, `SELECT user_id FROM dedicated_line_transfers WHERE id=$1 AND status='pending'`, id).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, service.ErrLineChanged
	}
	if err != nil {
		return 0, err
	}
	tx, closeTx, err := beginPayerBillingTransaction(ctx, r.db, userID, true)
	if err != nil {
		return 0, err
	}
	defer closeTx()
	// Freeze takes the payer lock before inserting a pending transfer. Use the
	// same lock order across instances, including after a subsequent top-up.
	var lockedUserID int64
	if err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE`, userID).Scan(&lockedUserID); err != nil {
		return 0, err
	}
	status := "returned"
	if complete {
		status = "completed"
	}
	var amount decimal.Decimal
	var lineID int64
	err = tx.QueryRowContext(ctx, `UPDATE dedicated_line_transfers SET status=$1,processed_at=NOW(),processed_by=$2
 WHERE id=$3 AND status='pending' AND user_id=$4 RETURNING amount,line_id`, status, adminID, id, userID).Scan(&amount, &lineID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, service.ErrLineChanged
	}
	if err != nil {
		return 0, err
	}
	// Do not touch subsequent deposits or unrelated image holds. Returning a
	// rejected application is not a new recharge.
	err = lineAffected(tx.ExecContext(ctx, `UPDATE users SET frozen_balance=frozen_balance-$1,
 balance=balance+CASE WHEN $2::boolean THEN 0 ELSE $1::numeric END,updated_at=NOW()
 WHERE id=$3 AND frozen_balance>=$1`, amount, complete, userID))
	if err != nil {
		return 0, fmt.Errorf("settle dedicated line transfer: %w", err)
	}
	err = lineAffected(tx.ExecContext(ctx, `UPDATE dedicated_lines SET revision=revision+1,
 attempted_at=NULL,checked_at=CASE WHEN $1::boolean THEN NULL ELSE checked_at END
 WHERE id=$2 AND user_id=$3`, complete, lineID, userID))
	if err != nil {
		return 0, err
	}
	return userID, tx.Commit()
}

func (r *dedicatedLineRepository) Pending(ctx context.Context) ([]service.LineTransfer, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT t.id,t.user_id,u.email,l.name,t.key_tail,t.amount,t.cost_units,t.status,t.created_at
 FROM dedicated_line_transfers t JOIN users u ON u.id=t.user_id JOIN dedicated_lines l ON l.id=t.line_id
 WHERE t.status='pending' ORDER BY t.id LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := make([]service.LineTransfer, 0)
	for rows.Next() {
		var t service.LineTransfer
		if err = rows.Scan(&t.ID, &t.UserID, &t.Email, &t.Name, &t.KeyTail, &t.Amount, &t.CostUnits, &t.Status, &t.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, t)
	}
	return result, rows.Err()
}
