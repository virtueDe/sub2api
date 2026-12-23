package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/shopspring/decimal"
)

// PublishUsage already holds the line lock and has copied this batch in the
// same transaction. Never bill a request that overlaps a quota-based invoice.
func publishRecordBills(ctx context.Context, tx *sql.Tx, line *service.DedicatedLine, batchID int64, periods []service.LineRecordPeriod) error {
	if len(periods) == 0 {
		return nil
	}
	var overlap bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
        SELECT 1 FROM dedicated_line_bills b
        JOIN dedicated_line_usage_records r ON r.line_id=b.line_id AND r.batch_id=$1
        AND r.used_at >= (b.period_start AT TIME ZONE 'Asia/Shanghai')
        AND r.used_at < (b.period_end AT TIME ZONE 'Asia/Shanghai')
        WHERE b.line_id=$2 AND b.key_digest=$3 AND b.user_id=$4
        AND (b.settlement_method <> 'records' OR b.settlement_cycle <> $5)
        AND r.usage_type IN ('消耗','消费'))`, batchID, line.ID, line.KeyDigest, line.UserID, line.SettlementCycle).Scan(&overlap)
	if err != nil {
		return err
	}
	if overlap {
		return service.ErrLineBillOverlap
	}
	for _, p := range periods {
		if err = appendRecordBill(ctx, tx, line, p); err != nil {
			return err
		}
	}
	return nil
}

func appendRecordBill(ctx context.Context, tx *sql.Tx, l *service.DedicatedLine, p service.LineRecordPeriod) error {
	var id int64
	var status, method string
	var previous []byte
	var amount decimal.Decimal
	err := tx.QueryRowContext(ctx, `SELECT id,status,settlement_method,model_items,amount
        FROM dedicated_line_bills WHERE line_id=$1 AND key_digest=$2 AND user_id=$3
        AND period_start=$4 AND period_end=$5 FOR UPDATE`, l.ID, l.KeyDigest, l.UserID, p.Start, p.End).
		Scan(&id, &status, &method, &previous, &amount)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if status == "paid" {
		return service.ErrLineBillSettled
	}
	if id != 0 && method != service.LineMethodRecords {
		return service.ErrLineBillOverlap
	}
	if !amount.Add(p.Amount).LessThan(decimal.New(1, 12)) {
		return service.ErrLineBillChanged
	}
	merged, err := service.MergeLineModelItems(previous, p.Items)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	if id != 0 {
		return lineAffected(tx.ExecContext(ctx, `UPDATE dedicated_line_bills
          SET amount=amount+$2,usage_count=usage_count+$3,model_items=$4::jsonb,last_usage_import_at=NOW()
          WHERE id=$1 AND status='unpaid'`, id, p.Amount, p.Count, string(encoded)))
	}
	return lineAffected(tx.ExecContext(ctx, `INSERT INTO dedicated_line_bills
      (line_id,user_id,key_digest,line_name,key_tail,settlement_cycle,period_start,period_end,
       used_units,cost_price,sale_price,amount,settlement_method,usage_count,model_items,last_usage_import_at)
      VALUES ($1,$2,$3,$4,$5,$6,$7,$8,0,$9,$10,$11,'records',$12,$13::jsonb,NOW())`,
		l.ID, l.UserID, l.KeyDigest, l.Name, l.KeyTail, l.SettlementCycle, p.Start, p.End,
		l.Cost, l.Sale, p.Amount, p.Count, string(encoded)))
}

// Check at preview as well as under the row lock during confirmation.
func (r *dedicatedLineRepository) HasPaidRecordPeriods(ctx context.Context, l *service.DedicatedLine, starts []time.Time) (bool, error) {
	var paid bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dedicated_line_bills WHERE
        line_id=$1 AND user_id=$2 AND key_digest=$3 AND settlement_method='records'
        AND settlement_cycle=$4 AND status='paid' AND period_start=ANY($5::timestamptz[]))`,
		l.ID, l.UserID, l.KeyDigest, l.SettlementCycle, pq.Array(starts)).Scan(&paid)
	return paid, err
}
