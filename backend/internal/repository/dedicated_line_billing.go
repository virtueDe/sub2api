package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type dedicatedLineBillingTx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func insertRunpayBillTx(ctx context.Context, tx dedicatedLineBillingTx, line *service.DedicatedLine, periodEnd time.Time, usedUnits int64, review bool) error {
	if line == nil || line.BillingPeriodStart == nil || !periodEnd.After(*line.BillingPeriodStart) || usedUnits <= 0 {
		return nil
	}
	amount := service.DedicatedLineRunpayAmount(usedUnits, line.BillingCost, line.BillingSale)
	_, err := tx.ExecContext(ctx, `INSERT INTO dedicated_line_bills
 (line_id,user_id,key_digest,line_name,key_tail,settlement_cycle,period_start,period_end,used_units,cost_price,sale_price,amount,review_required)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
 ON CONFLICT(line_id,key_digest,period_start,period_end) DO NOTHING`,
		line.ID, line.UserID, line.KeyDigest, line.Name, line.KeyTail, line.SettlementCycle, line.BillingPeriodStart, periodEnd,
		usedUnits, line.BillingCost, line.BillingSale, amount, review)
	return err
}

func (r *dedicatedLineRepository) RecordRunpayBilling(ctx context.Context, lineID, revision int64, observedAt time.Time) (*service.DedicatedLineBill, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	line := &service.DedicatedLine{}
	err = tx.QueryRowContext(ctx, `SELECT id,user_id,name,key_digest,key_tail,billing_mode,settlement_cycle,
 billing_period_start,billing_period_used,COALESCE(billing_cost_price,0),COALESCE(billing_sale_price,0),
 cost_price,sale_price,COALESCE(used,0)
 FROM dedicated_lines WHERE id=$1 AND revision=$2 AND enabled AND settlement_method='quota' FOR NO KEY UPDATE`, lineID, revision).Scan(
		&line.ID, &line.UserID, &line.Name, &line.KeyDigest, &line.KeyTail, &line.BillingMode, &line.SettlementCycle,
		&line.BillingPeriodStart, &line.BillingPeriodUsed, &line.BillingCost, &line.BillingSale, &line.Cost, &line.Sale, &line.Quota.Used)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if line.BillingMode != service.DedicatedLineBillingRunpay || line.BillingPeriodStart == nil {
		return nil, tx.Commit()
	}
	periodEnd, ok := service.NextDedicatedLineBillingBoundary(*line.BillingPeriodStart, line.SettlementCycle)
	if !ok || observedAt.Before(periodEnd) {
		return nil, tx.Commit()
	}
	review := false
	closeAt := periodEnd
	if service.DedicatedLineRunpayReviewRequired(periodEnd, line.SettlementCycle, observedAt) {
		// A complete additional billing interval passed without a successful
		// boundary observation. Preserve the accumulated amount in one flagged
		// reconciliation period instead of silently assigning it to one week/day.
		review = true
		closeAt = observedAt
	}
	var bill service.DedicatedLineBill
	if line.BillingPeriodUsed > 0 {
		if err = insertRunpayBillTx(ctx, tx, line, closeAt, line.BillingPeriodUsed, review); err != nil {
			return nil, err
		}
		err = tx.QueryRowContext(ctx, `SELECT id,line_id,user_id,line_name,key_tail,settlement_cycle,period_start,period_end,used_units,
 cost_price,sale_price,amount,status,review_required,generated_at,settled_at,settled_by
 FROM dedicated_line_bills WHERE line_id=$1 AND key_digest=$2 AND period_start=$3 AND period_end=$4`,
			line.ID, line.KeyDigest, line.BillingPeriodStart, closeAt).Scan(
			&bill.ID, &bill.LineID, &bill.UserID, &bill.LineName, &bill.KeyTail, &bill.Cycle, &bill.PeriodStart, &bill.PeriodEnd,
			&bill.UsedUnits, &bill.CostPrice, &bill.SalePrice, &bill.Amount, &bill.Status, &bill.ReviewRequired,
			&bill.GeneratedAt, &bill.SettledAt, &bill.SettledBy)
		if err != nil {
			return nil, err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE dedicated_lines SET billing_period_start=$2,billing_period_used=0,
 billing_cost_price=cost_price,billing_sale_price=sale_price
 WHERE id=$1 AND revision=$3 AND enabled`, line.ID, closeAt, revision)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if bill.ID == 0 {
		return nil, nil
	}
	return &bill, nil
}

func scanDedicatedLineBill(row dedicatedLineScanner) (service.DedicatedLineBill, error) {
	var bill service.DedicatedLineBill
	var items []byte
	err := row.Scan(&bill.ID, &bill.LineID, &bill.UserID, &bill.LineName, &bill.KeyTail, &bill.Cycle, &bill.PeriodStart,
		&bill.PeriodEnd, &bill.UsedUnits, &bill.CostPrice, &bill.SalePrice, &bill.Amount, &bill.Status,
		&bill.ReviewRequired, &bill.GeneratedAt, &bill.SettledAt, &bill.SettledBy, &bill.SettlementMethod, &items, &bill.UsageCount)
	if err == nil {
		err = json.Unmarshal(items, &bill.ModelItems)
	}
	return bill, err
}

func (r *dedicatedLineRepository) UnpaidRunpayBillsByKey(ctx context.Context, userID int64) ([]service.RunpayKeyBills, error) {
	// Use the latest bill's display name even if the line was renamed between periods.
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT ON (line_id,key_digest)
 line_id,key_digest,line_name,key_tail,COUNT(*) OVER (PARTITION BY line_id,key_digest),id
 FROM dedicated_line_bills WHERE user_id=$1 AND status='unpaid'
 ORDER BY line_id,key_digest,id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var groups []service.RunpayKeyBills
	for rows.Next() {
		var group service.RunpayKeyBills
		if err = rows.Scan(&group.LineID, &group.KeyDigest, &group.Name, &group.KeyTail, &group.UnpaidPeriods, &group.AnchorBillID); err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, rows.Err()
}

func (r *dedicatedLineRepository) ListUserRunpayBills(ctx context.Context, userID int64, q service.UserRunpayBillQuery) (service.UserRunpayBillPage, error) {
	result := service.UserRunpayBillPage{Items: []service.UserRunpayBill{}, Page: q.Page, PageSize: q.PageSize}
	// Pin the digest for both reads. An old card can point to a bill even after it
	// is paid, but never to the replacement key with the same line ID and tail.
	source := `SELECT key_digest FROM dedicated_lines
 WHERE user_id=$1 AND id=$2 AND revision=$3 AND enabled AND billing_mode='runpay'`
	ref := q.Revision
	if q.AnchorBillID > 0 {
		source = `SELECT key_digest FROM dedicated_line_bills WHERE user_id=$1 AND line_id=$2 AND id=$3`
		ref = q.AnchorBillID
	}
	var digest string
	err := r.db.QueryRowContext(ctx, `SELECT k.key_digest, COUNT(b.id) FROM (`+source+`) k
 LEFT JOIN dedicated_line_bills b ON b.user_id=$1 AND b.line_id=$2 AND b.key_digest=k.key_digest AND b.status=$4
 GROUP BY k.key_digest`, userID, q.LineID, ref, q.Status).Scan(&digest, &result.Total)
	if errors.Is(err, sql.ErrNoRows) {
		return result, service.ErrLineUnavailable
	}
	if err != nil || result.Total == 0 {
		return result, err
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id,period_start,period_end,amount,status,review_required,settlement_method,model_items
 FROM dedicated_line_bills WHERE user_id=$1 AND line_id=$2 AND key_digest=$3 AND status=$4
 ORDER BY period_end DESC,id DESC LIMIT $5 OFFSET $6`,
		userID, q.LineID, digest, q.Status, q.PageSize, int64(q.Page-1)*int64(q.PageSize))
	if err != nil {
		return result, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var bill service.UserRunpayBill
		var items []byte
		if err = rows.Scan(&bill.ID, &bill.PeriodStart, &bill.PeriodEnd, &bill.Amount, &bill.Status, &bill.ReviewRequired, &bill.SettlementMethod, &items); err != nil {
			return result, err
		}
		if err = json.Unmarshal(items, &bill.ModelItems); err != nil {
			return result, err
		}
		result.Items = append(result.Items, bill)
	}
	return result, rows.Err()
}

func (r *dedicatedLineRepository) ListRunpayBills(ctx context.Context, userID int64, page, pageSize int) (service.DedicatedLineBillPage, error) {
	result := service.DedicatedLineBillPage{Items: []service.DedicatedLineBill{}, Page: page, PageSize: pageSize}
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dedicated_line_bills WHERE user_id=$1`, userID).Scan(&result.Total); err != nil {
		return result, err
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id,line_id,user_id,line_name,key_tail,settlement_cycle,period_start,period_end,used_units,
 cost_price,sale_price,amount,status,review_required,generated_at,settled_at,settled_by,settlement_method,model_items,usage_count
 FROM dedicated_line_bills WHERE user_id=$1 ORDER BY period_end DESC,id DESC LIMIT $2 OFFSET $3`,
		userID, pageSize, (page-1)*pageSize)
	if err != nil {
		return result, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		bill, scanErr := scanDedicatedLineBill(rows)
		if scanErr != nil {
			return result, scanErr
		}
		result.Items = append(result.Items, bill)
	}
	return result, rows.Err()
}

func (r *dedicatedLineRepository) SettleRunpayBill(ctx context.Context, userID, billID, adminID, expectedCount int64) error {
	// Each appended record increases usage_count. Do not settle a larger bill
	// than the one the administrator confirmed. Quota bills always use zero.
	result, err := r.db.ExecContext(ctx, `UPDATE dedicated_line_bills SET status='paid',settled_at=NOW(),settled_by=$3
 WHERE user_id=$1 AND id=$2 AND status='unpaid' AND usage_count=$4`, userID, billID, adminID, expectedCount)
	if err != nil {
		return err
	}
	if rows, rowsErr := result.RowsAffected(); rowsErr != nil {
		return rowsErr
	} else if rows == 1 {
		return nil
	}
	var status string
	err = r.db.QueryRowContext(ctx, `SELECT status FROM dedicated_line_bills WHERE user_id=$1 AND id=$2`, userID, billID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrLineUnavailable
	}
	if err != nil {
		return err
	}
	if status == "paid" {
		return nil
	}
	return service.ErrLineBillChanged
}

func (r *dedicatedLineRepository) DueRunpayBillNotifications(ctx context.Context) ([]service.DedicatedLineBill, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,line_id,user_id,line_name,key_tail,settlement_cycle,period_start,period_end,used_units,
 cost_price,sale_price,amount,status,review_required,generated_at,settled_at,settled_by,settlement_method,model_items,usage_count
 FROM dedicated_line_bills WHERE status='unpaid' AND
 ((user_notified_at IS NULL AND (user_notification_claimed_at IS NULL OR user_notification_claimed_at<NOW()-interval '5 minutes')) OR
  (admin_notified_at IS NULL AND (admin_notification_claimed_at IS NULL OR admin_notification_claimed_at<NOW()-interval '5 minutes')))
 ORDER BY id LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	bills := make([]service.DedicatedLineBill, 0)
	for rows.Next() {
		bill, scanErr := scanDedicatedLineBill(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		bills = append(bills, bill)
	}
	return bills, rows.Err()
}

func (r *dedicatedLineRepository) ClaimRunpayBillNotification(ctx context.Context, billID int64, recipient string) (bool, error) {
	var column string
	switch recipient {
	case "user":
		column = "user"
	case "admin":
		column = "admin"
	default:
		return false, service.ErrLineChanged
	}
	query := `UPDATE dedicated_line_bills SET ` + column + `_notification_claimed_at=NOW()
 WHERE id=$1 AND status='unpaid' AND ` + column + `_notified_at IS NULL AND
 (` + column + `_notification_claimed_at IS NULL OR ` + column + `_notification_claimed_at<NOW()-interval '5 minutes')`
	return lineClaim(r.db.ExecContext(ctx, query, billID))
}

func (r *dedicatedLineRepository) MarkRunpayBillNotified(ctx context.Context, billID int64, recipient string) error {
	var column string
	switch recipient {
	case "user":
		column = "user"
	case "admin":
		column = "admin"
	default:
		return service.ErrLineChanged
	}
	_, err := r.db.ExecContext(ctx, `UPDATE dedicated_line_bills SET `+column+`_notified_at=NOW(),`+column+`_notification_claimed_at=NULL
 WHERE id=$1 AND status='unpaid'`, billID)
	return err
}
