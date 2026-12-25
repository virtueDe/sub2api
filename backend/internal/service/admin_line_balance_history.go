package service

import (
	"context"
	"fmt"
	"time"
)

// These are history filters only. They are never issued as redeem codes.
const (
	historyLineTransfer = "dedicated_line_transfer"
	historyLineReturn   = "dedicated_line_return"
)

// Freeze moves available balance on application. Completion only settles the
// hold, whereas a return is a second, positive movement at processing time.
const lineHistoryEvents = `
WITH transfers AS (
    SELECT id, line_id, status, amount, created_at, processed_at
    FROM dedicated_line_transfers WHERE user_id = $1
), events AS (
    SELECT id, line_id, status, '` + historyLineTransfer + `' AS kind,
           -amount AS value, created_at AS occurred_at
    FROM transfers
    UNION ALL
    SELECT id, line_id, status, '` + historyLineReturn + `', amount, processed_at
    FROM transfers WHERE status = 'returned'
), filtered AS (
    SELECT * FROM events WHERE $2 = '' OR kind = $2
)
`

func (s *adminServiceImpl) listLineBalanceHistory(ctx context.Context, userID int64, codeType string, offset, limit int) ([]RedeemCode, int64, error) {
	if s.entClient == nil {
		return nil, 0, fmt.Errorf("dedicated line balance history requires a database client")
	}
	rows, err := s.entClient.QueryContext(ctx, lineHistoryEvents+`
SELECT id, line_id, status, kind, value, occurred_at, COUNT(*) OVER ()
FROM filtered
ORDER BY occurred_at DESC, id DESC, value DESC
LIMIT $3 OFFSET $4`, userID, codeType, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	var total int64
	var codes []RedeemCode
	for rows.Next() {
		var code RedeemCode
		var lineID int64
		var at time.Time
		if err := rows.Scan(&code.ID, &lineID, &code.Status, &code.Type, &code.Value, &at, &total); err != nil {
			return nil, 0, err
		}
		code.Code = fmt.Sprintf("DL-%d", lineID)
		code.UsedBy = &userID
		code.UsedAt = &at
		code.CreatedAt = at
		codes = append(codes, code)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	// A window count is absent when the requested page is past the last row.
	if offset > 0 && len(codes) == 0 {
		count, err := s.entClient.QueryContext(ctx, lineHistoryEvents+"SELECT COUNT(*) FROM filtered", userID, codeType)
		if err != nil {
			return nil, 0, err
		}
		defer func() { _ = count.Close() }()
		if !count.Next() {
			if err := count.Err(); err != nil {
				return nil, 0, err
			}
			return nil, 0, fmt.Errorf("count dedicated line balance history returned no rows")
		}
		if err := count.Scan(&total); err != nil {
			return nil, 0, err
		}
		return codes, total, count.Err()
	}
	return codes, total, nil
}
