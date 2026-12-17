//go:build integration

package repository

import (
	"context"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestDedicatedLineTransfersAndAlerts(t *testing.T) {
	ctx := context.Background()
	uid := mustCreateUser(t, testEntClient(t), &service.User{Balance: 12.34567891}).ID
	admin := mustCreateUser(t, testEntClient(t), &service.User{Role: service.RoleAdmin}).ID
	r := NewDedicatedLineRepository(integrationDB)
	exec := func(query string) {
		t.Helper()
		_, err := integrationDB.Exec(query, uid)
		require.NoError(t, err)
	}
	// The concurrent transactions commit to the shared integration database.
	t.Cleanup(func() {
		exec("DELETE FROM dedicated_line_transfers WHERE user_id=$1")
		exec("DELETE FROM dedicated_lines WHERE user_id=$1")
		_, err := integrationDB.Exec("DELETE FROM users WHERE id IN ($1, $2)", uid, admin)
		require.NoError(t, err)
	})
	wallet := func(balance, frozen string) {
		t.Helper()
		var b, f string
		require.NoError(t, integrationDB.QueryRow("SELECT balance::text,frozen_balance::text FROM users WHERE id=$1", uid).Scan(&b, &f))
		require.Equal(t, balance, b)
		require.Equal(t, frozen, f)
	}
	get := func() *service.DedicatedLine {
		t.Helper()
		l, err := r.Get(ctx, uid)
		require.NoError(t, err)
		require.NotNil(t, l)
		return l
	}
	compete := func(fn func() error) {
		t.Helper()
		var wg sync.WaitGroup
		results := make(chan error, 4)
		for range 4 {
			wg.Go(func() { results <- fn() })
		}
		wg.Wait()
		close(results)
		successes := 0
		for err := range results {
			if err == nil {
				successes++
			} else {
				require.ErrorIs(t, err, service.ErrLineChanged)
			}
		}
		require.Equal(t, 1, successes)
	}
	amount := decimal.RequireFromString("12.34567891")
	require.ErrorIs(t, r.Freeze(ctx, uid, 1, amount), service.ErrLineChanged)
	l := &service.DedicatedLine{UserID: uid, KeyDigest: uuid.NewString(), KeyTail: "test", EncryptedKey: "test",
		LineSettings: service.LineSettings{Name: "test", Endpoint: "https://example.com/api/usage/token/", Cost: decimal.NewFromInt(2), Sale: decimal.NewFromInt(3)},
		Quota:        service.LineQuota{Granted: 5000000, Available: 5000000}}
	require.NoError(t, r.Save(ctx, l))
	l = get()
	require.NoError(t, r.Save(ctx, l))
	require.ErrorIs(t, r.Save(ctx, l), service.ErrLineChanged)
	l = get()
	require.ErrorIs(t, r.Freeze(ctx, uid, l.Revision, decimal.NewFromInt(1)), service.ErrLineChanged)
	exec("UPDATE users SET frozen_balance=2 WHERE id=$1")
	compete(func() error { return r.Freeze(ctx, uid, l.Revision, amount) })
	wallet("0.00000000", "14.34567891")
	l = get()
	require.Equal(t, "pending", l.Latest.Status)
	created := l.Latest
	require.NotNil(t, created)
	require.ErrorIs(t, r.Disable(ctx, uid, l.Revision), service.ErrLineChanged)
	require.ErrorIs(t, r.Save(ctx, l), service.ErrLineChanged)
	pending, err := r.Pending(ctx)
	require.NoError(t, err)
	found := false
	for _, p := range pending {
		if p.UserID == uid {
			found = true
			require.EqualValues(t, 4115226, p.CostUnits)
			require.True(t, p.Amount.Equal(amount))
		}
	}
	require.True(t, found)
	notifications, err := r.DueTransferNotifications(ctx)
	require.NoError(t, err)
	notifications = transfersForUser(notifications, uid)
	require.Len(t, notifications, 1)
	require.Equal(t, created.ID, notifications[0].ID)
	claimed, err := r.ClaimTransferNotification(ctx, created.ID)
	require.NoError(t, err)
	require.True(t, claimed)
	claimed, err = r.ClaimTransferNotification(ctx, created.ID)
	require.NoError(t, err)
	require.False(t, claimed)
	require.NoError(t, r.MarkTransferNotified(ctx, created.ID))
	notifications, err = r.DueTransferNotifications(ctx)
	require.NoError(t, err)
	require.Empty(t, transfersForUser(notifications, uid))
	exec("UPDATE users SET balance=3 WHERE id=$1")
	require.ErrorIs(t, r.Freeze(ctx, uid, l.Revision, decimal.NewFromInt(3)), service.ErrLinePending)
	compete(func() error { _, e := r.Resolve(ctx, l.Latest.ID, admin, true); return e })
	wallet("3.00000000", "2.00000000")
	l = get()
	require.Equal(t, "completed", l.Latest.Status)
	require.NoError(t, r.Freeze(ctx, uid, l.Revision, decimal.NewFromInt(3)))
	l = get()
	second := l.Latest
	require.NotNil(t, second)
	notifications, err = r.DueTransferNotifications(ctx)
	require.NoError(t, err)
	notifications = transfersForUser(notifications, uid)
	require.Len(t, notifications, 1)
	require.Equal(t, second.ID, notifications[0].ID)
	l = get()
	_, err = r.Resolve(ctx, l.Latest.ID, admin, false)
	require.NoError(t, err)
	wallet("3.00000000", "2.00000000")
	require.ErrorIs(t, r.Freeze(ctx, uid, l.Revision, decimal.NewFromInt(3)), service.ErrLineChanged)
	l = get()
	require.Equal(t, "returned", l.Latest.Status)
	ids, err := r.Due(ctx)
	require.NoError(t, err)
	require.Contains(t, ids, uid)
	claimed, err = r.ClaimCheck(ctx, l)
	require.NoError(t, err)
	require.True(t, claimed)
	claimed, err = r.ClaimCheck(ctx, l)
	require.NoError(t, err)
	require.False(t, claimed)
	zero := &service.LineQuota{Granted: 5, Used: 5}
	require.NoError(t, r.RecordCheck(ctx, l, zero))
	l = get()
	require.NotNil(t, l.ExhaustedAt)
	claimed, err = r.ClaimAlert(ctx, l)
	require.NoError(t, err)
	require.True(t, claimed)
	claimed, err = r.ClaimAlert(ctx, l)
	require.NoError(t, err)
	require.False(t, claimed)
	exec("UPDATE dedicated_lines SET alert_claimed_at=NOW()-interval '6 minutes' WHERE user_id=$1")
	require.NoError(t, r.RecordCheck(ctx, l, nil))
	claimed, err = r.ClaimAlert(ctx, get())
	require.NoError(t, err)
	require.True(t, claimed)
	require.NoError(t, r.MarkAlerted(ctx, l))
	require.NoError(t, r.RecordCheck(ctx, l, nil))
	require.True(t, get().Failed)
	require.NoError(t, r.RecordCheck(ctx, l, zero))
	claimed, err = r.ClaimAlert(ctx, get())
	require.NoError(t, err)
	require.False(t, claimed)
	require.NoError(t, r.RecordCheck(ctx, l, &service.LineQuota{Granted: 8, Available: 3, Used: 5}))
	require.Nil(t, get().ExhaustedAt)
	require.NoError(t, r.RecordCheck(ctx, l, zero))
	claimed, err = r.ClaimAlert(ctx, get())
	require.NoError(t, err)
	require.True(t, claimed)
	old := get()
	l.KeyDigest = uuid.NewString()
	l.Quota = service.LineQuota{Granted: 20, Available: 20}
	require.NoError(t, r.Save(ctx, l))
	require.NoError(t, r.RecordCheck(ctx, old, zero))
	l = get()
	require.Nil(t, l.ExhaustedAt)
	require.EqualValues(t, 20, l.Quota.Available)
	require.NoError(t, r.Disable(ctx, uid, l.Revision))
	l = get()
	require.False(t, l.Enabled)
	require.ErrorIs(t, r.Freeze(ctx, uid, l.Revision, decimal.NewFromInt(3)), service.ErrLineChanged)
}

func transfersForUser(transfers []service.LineTransfer, userID int64) []service.LineTransfer {
	filtered := make([]service.LineTransfer, 0, len(transfers))
	for _, transfer := range transfers {
		if transfer.UserID == userID {
			filtered = append(filtered, transfer)
		}
	}
	return filtered
}

func TestDedicatedLineUserAlerts(t *testing.T) {
	ctx := context.Background()
	u := mustCreateUser(t, testEntClient(t), &service.User{Email: uuid.NewString() + "@example.test"})
	r := NewDedicatedLineRepository(integrationDB)
	exec := func(query string) {
		t.Helper()
		_, err := integrationDB.Exec(query, u.ID)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		exec("DELETE FROM dedicated_lines WHERE user_id=$1")
		exec("DELETE FROM users WHERE id=$1")
	})
	prefs := func() *service.User {
		t.Helper()
		user, err := r.LineNotifyUser(ctx, u.ID)
		require.NoError(t, err)
		require.NotNil(t, user)
		return user
	}
	require.Empty(t, prefs().Email)
	exec(`INSERT INTO auth_identities(user_id,provider_type,provider_key,provider_subject)
 SELECT id,'email','email',upper(email) FROM users WHERE id=$1`)
	require.Empty(t, prefs().Email)
	exec("UPDATE auth_identities SET verified_at=NOW() WHERE user_id=$1")
	require.Equal(t, u.Email, prefs().Email)
	exec(`UPDATE users SET email='new-'||email,balance_notify_threshold=10,
 balance_notify_extra_emails='[{"email":"extra@example.test","verified":true}]' WHERE id=$1`)
	p := prefs()
	require.Empty(t, p.Email)
	require.Equal(t, 10.0, *p.BalanceNotifyThreshold)
	require.Len(t, p.BalanceNotifyExtraEmails, 1)
	require.True(t, p.BalanceNotifyExtraEmails[0].Verified)

	line := &service.DedicatedLine{UserID: u.ID, KeyDigest: uuid.NewString(), KeyTail: "A8F2", EncryptedKey: "test",
		LineSettings: service.LineSettings{Name: "test", Endpoint: "https://example.test/api/usage/token/", Cost: decimal.NewFromInt(1), Sale: decimal.NewFromInt(2)},
		Quota:        service.LineQuota{Granted: 5000000, Available: 1000000}}
	require.NoError(t, r.Save(ctx, line))
	get := func() *service.DedicatedLine {
		t.Helper()
		l, err := r.Get(ctx, u.ID)
		require.NoError(t, err)
		require.NotNil(t, l)
		return l
	}
	line = get()
	ids, err := r.Due(ctx)
	require.NoError(t, err)
	require.Contains(t, ids, u.ID)
	threshold := decimal.NewFromInt(5)
	claim := func(l *service.DedicatedLine, hash string) int64 {
		t.Helper()
		id, err := r.ClaimUserAlert(ctx, l, hash, threshold)
		require.NoError(t, err)
		return id
	}
	check := func(available int64) {
		t.Helper()
		require.NoError(t, r.RecordCheck(ctx, line, &service.LineQuota{Granted: 5000000, Available: available}))
		line = get()
	}
	var wg sync.WaitGroup
	var results [4]int64
	var errs [4]error
	for i := range results {
		wg.Go(func() { results[i], errs[i] = r.ClaimUserAlert(ctx, line, "alice", threshold) })
	}
	wg.Wait()
	var lowID int64
	for i, id := range results {
		require.NoError(t, errs[i])
		if id > 0 {
			require.Zero(t, lowID)
			lowID = id
		}
	}
	require.Positive(t, lowID)
	require.NoError(t, r.MarkUserAlerted(ctx, lowID))
	bob := claim(line, "bob")
	require.Positive(t, bob)
	require.Zero(t, claim(line, "bob"))
	exec(`UPDATE dedicated_line_user_alerts SET claimed_at=NOW()-interval '6 minutes'
 WHERE line_id=(SELECT id FROM dedicated_lines WHERE user_id=$1)`)
	retry := claim(line, "bob")
	require.Positive(t, retry)
	require.NotEqual(t, bob, retry)
	require.Zero(t, claim(line, "alice"))
	require.NoError(t, r.RecordCheck(ctx, line, nil))
	require.Zero(t, claim(get(), "charlie"))
	check(500000)
	require.Zero(t, claim(line, "alice"))
	check(0)
	emptyID := claim(line, "alice")
	require.Positive(t, emptyID)
	require.NotEqual(t, lowID, emptyID)
	require.NoError(t, r.MarkUserAlerted(ctx, emptyID))
	directID := claim(line, "charlie")
	require.Positive(t, directID)
	require.NoError(t, r.MarkUserAlerted(ctx, directID))
	require.Zero(t, claim(line, "alice"))
	admin, err := r.ClaimAlert(ctx, line)
	require.NoError(t, err)
	require.True(t, admin)
	check(500000) // $2 partial recovery
	require.Zero(t, claim(line, "alice"))
	require.Zero(t, claim(line, "charlie"))
	check(0)
	require.Positive(t, claim(line, "alice"))
	require.Positive(t, claim(line, "charlie"))
	stale := line
	check(1250000) // $5 at sale price re-arms the low alert
	require.Zero(t, claim(stale, "charlie"))
	check(1000000)
	nextID := claim(line, "alice")
	require.Positive(t, nextID)
	require.NotEqual(t, lowID, nextID)
	require.NoError(t, r.MarkUserAlerted(ctx, lowID))
	var sent bool
	require.NoError(t, integrationDB.QueryRow("SELECT notified_at IS NOT NULL FROM dedicated_line_user_alerts WHERE id=$1", nextID).Scan(&sent))
	require.False(t, sent)
	require.NoError(t, r.Save(ctx, line))
	line = get()
	require.Zero(t, claim(line, "alice"))
	line.KeyDigest = uuid.NewString()
	require.NoError(t, r.Save(ctx, line))
	line = get()
	require.Positive(t, claim(line, "alice"))
	require.NoError(t, r.RecordCheck(ctx, line, &service.LineQuota{Unlimited: true}))
	require.Zero(t, claim(get(), "alice"))
	check(1000000)
	require.Positive(t, claim(line, "alice"))
}
