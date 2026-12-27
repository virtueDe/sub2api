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
	"github.com/shopspring/decimal"
)

type dedicatedLineRepository struct{ db *sql.DB }

func NewDedicatedLineRepository(db *sql.DB) service.DedicatedLineRepository {
	return &dedicatedLineRepository{db: db}
}

const dedicatedLineSelect = `SELECT l.id,l.user_id,l.name,l.endpoint,l.encrypted_key,l.key_digest,l.key_tail,
 l.cost_price,l.sale_price,l.revision,l.enabled,l.checked_at,l.query_failed,l.exhausted_at,
 l.billing_mode,l.settlement_cycle,l.settlement_method,l.model_prices,l.billing_period_start,l.billing_period_used,
 COALESCE(b.amount,0),COALESCE(b.usage_count,0),b.last_usage_import_at,
 COALESCE(l.billing_cost_price,0),COALESCE(l.billing_sale_price,0),
 COALESCE(l.granted,0),COALESCE(l.used,0),COALESCE(l.available,0),l.unlimited,u.balance,
 COALESCE(t.id,0),COALESCE(t.status,''),COALESCE(t.amount,0),COALESCE(t.created_at,l.updated_at),t.processed_at
 FROM dedicated_lines l JOIN users u ON u.id=l.user_id AND u.deleted_at IS NULL
 LEFT JOIN dedicated_line_bills b ON l.settlement_method='records' AND b.settlement_method='records'
 AND b.line_id=l.id AND b.user_id=l.user_id AND b.key_digest=l.key_digest AND b.settlement_cycle=l.settlement_cycle
 AND b.period_start=(date_trunc(CASE WHEN l.settlement_cycle='weekly' THEN 'week' ELSE 'day' END,
    NOW() AT TIME ZONE 'Asia/Shanghai') AT TIME ZONE 'Asia/Shanghai')
 LEFT JOIN LATERAL (SELECT id,status,amount,created_at,processed_at FROM dedicated_line_transfers
 WHERE line_id=l.id ORDER BY id DESC LIMIT 1) t ON TRUE`

type dedicatedLineScanner interface{ Scan(...any) error }

func scanDedicatedLine(row dedicatedLineScanner) (*service.DedicatedLine, error) {
	l := &service.DedicatedLine{}
	var t service.LineTransfer
	var prices []byte
	err := row.Scan(&l.ID, &l.UserID, &l.Name, &l.Endpoint, &l.EncryptedKey, &l.KeyDigest, &l.KeyTail,
		&l.Cost, &l.Sale, &l.Revision, &l.Enabled, &l.CheckedAt, &l.Failed, &l.ExhaustedAt,
		&l.BillingMode, &l.SettlementCycle, &l.SettlementMethod, &prices, &l.BillingPeriodStart, &l.BillingPeriodUsed,
		&l.RecordAmount, &l.RecordCount, &l.RecordUpdatedAt, &l.BillingCost, &l.BillingSale,
		&l.Quota.Granted, &l.Quota.Used, &l.Quota.Available, &l.Quota.Unlimited, &l.Balance,
		&t.ID, &t.Status, &t.Amount, &t.CreatedAt, &t.ProcessedAt)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(prices, &l.ModelPrices); err != nil {
		return nil, err
	}
	if t.ID != 0 {
		l.Latest = &t
	}
	return l, nil
}

func (r *dedicatedLineRepository) Get(ctx context.Context, lineID int64) (*service.DedicatedLine, error) {
	l, err := scanDedicatedLine(r.db.QueryRowContext(ctx, dedicatedLineSelect+` WHERE l.id=$1`, lineID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return l, err
}

func (r *dedicatedLineRepository) List(ctx context.Context, userID int64) ([]*service.DedicatedLine, error) {
	rows, err := r.db.QueryContext(ctx, dedicatedLineSelect+` WHERE l.user_id=$1 ORDER BY l.id`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	lines := make([]*service.DedicatedLine, 0)
	for rows.Next() {
		line, scanErr := scanDedicatedLine(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		lines = append(lines, line)
	}
	return lines, rows.Err()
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
	if l.BillingMode == "" {
		l.BillingMode = service.DedicatedLineBillingQuota
	}
	if l.SettlementCycle == "" {
		l.SettlementCycle = service.DedicatedLineSettlementDaily
	}
	if l.SettlementMethod == "" {
		l.SettlementMethod = service.LineMethodQuota
	}
	if l.ModelPrices == nil {
		l.ModelPrices = []service.LineModelPrice{}
	}
	prices, err := json.Marshal(l.ModelPrices)
	if err != nil {
		return err
	}
	q := l.Quota
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if l.Revision == 0 {
		err = lineAffected(tx.ExecContext(ctx, `INSERT INTO dedicated_lines
  (user_id,name,endpoint,encrypted_key,key_digest,key_tail,model,cost_price,sale_price,granted,used,available,unlimited,checked_at,attempted_at,exhausted_at,
   billing_mode,settlement_cycle,settlement_method,model_prices,billing_period_start,billing_period_used,billing_cost_price,billing_sale_price)
  SELECT id,$2,$3,$4,$5,$6,'',$7,$8,$9,$10,$11,$12,NOW(),NOW(),CASE WHEN $11::bigint=0 AND NOT $12::boolean THEN NOW() END,
   $13::varchar,$14::varchar,$15,$16::jsonb,CASE WHEN $13::varchar='runpay' THEN NOW() END,0,CASE WHEN $13::varchar='runpay' THEN $7::numeric END,CASE WHEN $13::varchar='runpay' THEN $8::numeric END
  FROM users WHERE id=$1 AND deleted_at IS NULL`, l.UserID, l.Name, l.Endpoint, l.EncryptedKey, l.KeyDigest, l.KeyTail, l.Cost, l.Sale,
			q.Granted, q.Used, q.Available, q.Unlimited, l.BillingMode, l.SettlementCycle, l.SettlementMethod, string(prices)))
	} else {
		// Serialize configuration writers without blocking a usage batch's
		// foreign-key read lock. Publication rechecks the revision after COPY.
		var old service.DedicatedLine
		err = tx.QueryRowContext(ctx, `SELECT id,user_id,name,endpoint,key_digest,key_tail,cost_price,sale_price,billing_mode,settlement_cycle,settlement_method,
  billing_period_start,billing_period_used,COALESCE(billing_cost_price,0),COALESCE(billing_sale_price,0),COALESCE(used,$4::bigint),enabled
  FROM dedicated_lines WHERE user_id=$1 AND id=$2 AND revision=$3
  AND NOT EXISTS (SELECT 1 FROM dedicated_line_transfers WHERE line_id=$2 AND status='pending') FOR NO KEY UPDATE`,
			l.UserID, l.ID, l.Revision, q.Used).Scan(&old.ID, &old.UserID, &old.Name, &old.Endpoint, &old.KeyDigest, &old.KeyTail,
			&old.Cost, &old.Sale, &old.BillingMode, &old.SettlementCycle, &old.SettlementMethod, &old.BillingPeriodStart, &old.BillingPeriodUsed,
			&old.BillingCost, &old.BillingSale, &old.Quota.Used, &old.Enabled)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrLineChanged
		}
		if err != nil {
			return err
		}

		// A lower reading can be stale. The same counter keeps its peak across
		// periods and reactivation. Only an active period accrues the delta.
		wasMetered := old.BillingMode == service.DedicatedLineBillingRunpay && old.SettlementMethod == service.LineMethodQuota
		sameCounter := wasMetered && l.KeyDigest == old.KeyDigest && l.Endpoint == old.Endpoint
		keepCounter := sameCounter && l.BillingMode == service.DedicatedLineBillingRunpay && l.SettlementMethod == service.LineMethodQuota
		keepPeriod := old.Enabled && keepCounter && l.SettlementCycle == old.SettlementCycle
		if sameCounter {
			peak := max(old.Quota.Used, q.Used)
			if old.Enabled {
				old.BillingPeriodUsed += peak - old.Quota.Used
			}
			if keepCounter {
				q.Used = peak
			}
		}
		if old.Enabled && wasMetered && !keepPeriod {
			err = insertRunpayBillTx(ctx, tx, &old, time.Now(), old.BillingPeriodUsed, false)
		}
		if err == nil {
			err = updateLineQuotaTx(ctx, tx, l, &q, `UPDATE dedicated_lines SET
  name=$2,endpoint=$3,encrypted_key=$4,key_digest=$5::varchar,key_tail=$6,cost_price=$7,sale_price=$8,
  granted=$9,used=$10,available=$11,unlimited=$12,billing_mode=$13::varchar,settlement_cycle=$14::varchar,
  settlement_method=$17::varchar,model_prices=$18::jsonb,
  billing_period_start=CASE WHEN $13::varchar='runpay' THEN CASE WHEN $19 THEN billing_period_start ELSE NOW() END END,
  billing_period_used=CASE WHEN $19 THEN $20::bigint ELSE 0 END,
  billing_cost_price=CASE WHEN $13::varchar='runpay' THEN CASE WHEN $19 THEN billing_cost_price ELSE $7::numeric END END,
  billing_sale_price=CASE WHEN $13::varchar='runpay' THEN CASE WHEN $19 THEN billing_sale_price ELSE $8::numeric END END,
  enabled=true,revision=revision+1,checked_at=NOW(),attempted_at=NOW(),updated_at=NOW(),query_failed=false,
  exhausted_at=CASE WHEN $11::bigint=0 AND NOT $12::boolean THEN COALESCE(CASE WHEN key_digest=$5 THEN exhausted_at END,NOW()) END,
  alert_claimed_at=CASE WHEN $11=0 AND NOT $12 AND key_digest=$5 THEN alert_claimed_at END,
  alerted_at=CASE WHEN $11=0 AND NOT $12 AND key_digest=$5 THEN alerted_at END
  WHERE user_id=$1 AND id=$16 AND revision=$15 AND NOT EXISTS
  (SELECT 1 FROM dedicated_line_transfers WHERE line_id=$16 AND status='pending') RETURNING id`,
				l.UserID, l.Name, l.Endpoint, l.EncryptedKey, l.KeyDigest, l.KeyTail, l.Cost, l.Sale,
				q.Granted, q.Used, q.Available, q.Unlimited, l.BillingMode, l.SettlementCycle, l.Revision, l.ID, l.SettlementMethod, string(prices),
				keepPeriod, old.BillingPeriodUsed)
		}
	}
	if isUniqueConstraintViolation(err) {
		return service.ErrLineDuplicate
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (r *dedicatedLineRepository) Disable(ctx context.Context, userID, lineID, revision int64) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	line := &service.DedicatedLine{}
	err = tx.QueryRowContext(ctx, `SELECT id,user_id,name,key_digest,key_tail,billing_mode,settlement_cycle,settlement_method,billing_period_start,billing_period_used,
 COALESCE(billing_cost_price,0),COALESCE(billing_sale_price,0)
 FROM dedicated_lines WHERE user_id=$1 AND id=$2 AND revision=$3 AND enabled
 AND NOT EXISTS (SELECT 1 FROM dedicated_line_transfers WHERE line_id=$2 AND status='pending') FOR NO KEY UPDATE`, userID, lineID, revision).Scan(
		&line.ID, &line.UserID, &line.Name, &line.KeyDigest, &line.KeyTail, &line.BillingMode, &line.SettlementCycle, &line.SettlementMethod, &line.BillingPeriodStart,
		&line.BillingPeriodUsed, &line.BillingCost, &line.BillingSale)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrLineChanged
	}
	if err != nil {
		return err
	}
	if line.BillingMode == service.DedicatedLineBillingRunpay && !line.BillsFromRecords() {
		if err = insertRunpayBillTx(ctx, tx, line, time.Now(), line.BillingPeriodUsed, false); err != nil {
			return err
		}
	}
	if err = lineAffected(tx.ExecContext(ctx, `UPDATE dedicated_lines SET enabled=false,revision=revision+1,updated_at=NOW(),
 billing_period_start=CASE WHEN billing_mode='runpay' THEN NOW() ELSE billing_period_start END,
 billing_period_used=CASE WHEN billing_mode='runpay' THEN 0 ELSE billing_period_used END,
 billing_cost_price=CASE WHEN billing_mode='runpay' THEN cost_price ELSE billing_cost_price END,
 billing_sale_price=CASE WHEN billing_mode='runpay' THEN sale_price ELSE billing_sale_price END
	 WHERE user_id=$1 AND id=$2 AND revision=$3 AND enabled`, userID, lineID, revision)); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *dedicatedLineRepository) Due(ctx context.Context) ([]int64, error) {
	// Include recent dashboard checks so they cannot starve the mail worker.
	// ClaimCheck still enforces the shared upstream request interval.
	rows, err := r.db.QueryContext(ctx, `SELECT l.id FROM dedicated_lines l JOIN users u ON u.id=l.user_id
 WHERE l.enabled AND l.settlement_method='quota' AND u.deleted_at IS NULL AND u.status='active'
 ORDER BY l.attempted_at NULLS FIRST`)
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
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Advance the counter and its period charge atomically against the stored
	// reading. A stale observation must not make recovery billable again.
	const metered = `billing_mode='runpay' AND settlement_method='quota' AND billing_period_start IS NOT NULL`
	err = updateLineQuotaTx(ctx, tx, l, q, `UPDATE dedicated_lines SET checked_at=NOW(),query_failed=false,
 granted=$3,used=CASE WHEN `+metered+` THEN GREATEST(used,$4::bigint) ELSE $4 END,available=$5,unlimited=$6,
 billing_period_used=CASE WHEN `+metered+` THEN
   billing_period_used + GREATEST($4::bigint-used,0)
   ELSE billing_period_used END,
 exhausted_at=CASE WHEN $5::bigint=0 AND NOT $6::boolean THEN COALESCE(exhausted_at,NOW()) END,
 alert_claimed_at=CASE WHEN $5=0 AND NOT $6 THEN alert_claimed_at END,
 alerted_at=CASE WHEN $5=0 AND NOT $6 THEN alerted_at END
 WHERE id=$1 AND revision=$2 AND enabled RETURNING id`, l.ID, l.Revision, q.Granted, q.Used, q.Available, q.Unlimited)
	if errors.Is(err, service.ErrLineChanged) {
		return nil // An in-flight check was superseded by a configuration change.
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Pulling quota from the dashboard, saving a binding and polling must all
// re-arm alerts atomically with the successful observation. A failed query
// never reaches this path. A partial top-up only re-arms exhaustion.
func updateLineQuotaTx(ctx context.Context, tx *sql.Tx, l *service.DedicatedLine, q *service.LineQuota, query string, args ...any) error {
	var id int64
	err := tx.QueryRowContext(ctx, query, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrLineChanged
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM dedicated_line_user_alerts
 WHERE line_id=$1 AND (key_digest<>$2 OR $3 OR threshold<=$4)`,
		id, l.KeyDigest, q.Unlimited, l.SaleAmount(q.Available))
	return err
}

// Load notification preferences without exposing unverified login addresses.
func (r *dedicatedLineRepository) LineNotifyUser(ctx context.Context, userID int64) (*service.User, error) {
	u := &service.User{ID: userID}
	var raw string
	err := r.db.QueryRowContext(ctx, `SELECT u.balance_notify_enabled,u.balance_notify_threshold_type,
 u.balance_notify_threshold,u.total_recharged,u.balance_notify_extra_emails,
 CASE WHEN EXISTS (SELECT 1 FROM auth_identities a WHERE a.user_id=u.id AND a.provider_type='email'
 AND a.verified_at IS NOT NULL AND lower(btrim(a.provider_subject))=lower(btrim(u.email)))
 THEN btrim(u.email) ELSE '' END
 FROM users u WHERE u.id=$1 AND u.deleted_at IS NULL AND u.status='active'`, userID).Scan(
		&u.BalanceNotifyEnabled, &u.BalanceNotifyThresholdType, &u.BalanceNotifyThreshold,
		&u.TotalRecharged, &raw, &u.Email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u.BalanceNotifyExtraEmails = service.ParseNotifyEmails(raw)
	if v := strings.TrimSpace(raw); v != "" && v != "[]" && len(u.BalanceNotifyExtraEmails) == 0 {
		return nil, errors.New("invalid dedicated line notification preferences")
	}
	return u, nil
}

func (r *dedicatedLineRepository) ClaimUserAlert(ctx context.Context, l *service.DedicatedLine, recipientHash string, threshold decimal.Decimal) (int64, error) {
	// Lock the observed binding before claiming. A concurrent recovery or key
	// change either invalidates this snapshot or clears the claim afterwards.
	// Exhaustion supersedes a low alert, including any in-flight delivery.
	// A small top-up must not downgrade the same episode into a new warning.
	var id int64
	err := r.db.QueryRowContext(ctx, `INSERT INTO dedicated_line_user_alerts AS a
 (line_id,key_digest,recipient_hash,exhausted_at,threshold)
 SELECT id,key_digest,$4,exhausted_at,$5 FROM dedicated_lines
 WHERE id=$1 AND revision=$2 AND checked_at=$3 AND enabled AND NOT query_failed AND NOT unlimited
 FOR NO KEY UPDATE
 ON CONFLICT (line_id,recipient_hash) DO UPDATE SET id=EXCLUDED.id,claimed_at=NOW(),notified_at=NULL,
 exhausted_at=EXCLUDED.exhausted_at,threshold=EXCLUDED.threshold
 WHERE (EXCLUDED.exhausted_at IS NOT NULL AND a.exhausted_at IS DISTINCT FROM EXCLUDED.exhausted_at)
 OR (a.notified_at IS NULL AND a.claimed_at<NOW()-interval '5 minutes')
 RETURNING id`, l.ID, l.Revision, l.CheckedAt, recipientHash, threshold).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (r *dedicatedLineRepository) MarkUserAlerted(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE dedicated_line_user_alerts SET notified_at=NOW() WHERE id=$1`, id)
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
func (r *dedicatedLineRepository) Freeze(ctx context.Context, userID, requestedLineID, revision int64, expected decimal.Decimal) error {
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
	 WHERE user_id=$1 AND id=$2 AND enabled AND revision=$3 AND billing_mode='quota'
	 RETURNING id,key_tail,ROUND($4::numeric * cost_price * $5::numeric / sale_price)`, userID, requestedLineID, revision, amount, service.DedicatedLineUnitsPerDollar).Scan(&lineID, &tail, &units)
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
