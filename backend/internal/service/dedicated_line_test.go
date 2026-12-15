//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

const sampleTokenQuota = `{"success":true,"data":{"total_granted":5000000,"total_used":1200000,"total_available":3800000,"unlimited_quota":false,"user_quota":{"total_available":999000000,"total_used":888000000}}}`

func TestDedicatedLineKeyOnly(t *testing.T) {
	q, err := decodeLineQuota(strings.NewReader(sampleTokenQuota))
	require.NoError(t, err)
	now := time.Now()
	line := DedicatedLine{LineSettings: LineSettings{Name: "Test", Endpoint: "https://line.example", Cost: decimal.NewFromInt(2), Sale: decimal.NewFromInt(3)}, Quota: *q,
		CheckedAt: &now, EncryptedKey: "encrypted", KeyDigest: "digest", Latest: &LineTransfer{ID: 1, CostUnits: 3000, Email: "hidden", Status: "pending"}}
	require.Nil(t, line.userView())
	line.Enabled = true
	view := line.userView()
	require.Equal(t, "15", view.Quota.Total.String())
	require.Equal(t, "3.6", view.Quota.Used.String())
	require.Equal(t, "11.4", view.Quota.Remaining.String())
	encoded, err := json.Marshal(view)
	require.NoError(t, err)
	for _, s := range []string{"user_quota", "999000000", "888000000", "endpoint", "encrypted", "hidden", "cost", "sale_price", "digest", "3800000"} {
		require.NotContains(t, string(encoded), s)
	}
}

func TestDedicatedLineQuotaRejectsMissingOrInvalid(t *testing.T) {
	for _, input := range []string{`{}`, `{"success":false,"data":{}}`, `{"success":true,"data":{"user_quota":{"total_available":0}}}`,
		`{"success":true,"data":{"total_granted":10,"total_used":10,"unlimited_quota":false}}`,
		`{"success":true,"data":{"total_granted":10,"total_used":0,"total_available":0}}`, sampleTokenQuota + strings.Repeat(" ", 65536)} {
		q, err := decodeLineQuota(strings.NewReader(input))
		require.ErrorIs(t, err, errLineQuery)
		require.Nil(t, q)
	}
	q, err := decodeLineQuota(strings.NewReader(`{"success":true,"data":{"total_used":40,"unlimited_quota":true,"user_quota":{"total_available":4745}}}`))
	require.NoError(t, err)
	require.True(t, q.Unlimited)
	require.Zero(t, q.Available)
}

type lineTestRepo struct {
	DedicatedLineRepository
	line              *DedicatedLine
	claimed, notified bool
}

func (r *lineTestRepo) Get(_ context.Context, id int64) (*DedicatedLine, error) {
	if r.line != nil && r.line.UserID == id {
		return r.line, nil
	}
	return nil, nil
}
func (r *lineTestRepo) Save(_ context.Context, l *DedicatedLine) error {
	r.line = l
	return nil
}
func (r *lineTestRepo) ClaimCheck(context.Context, *DedicatedLine) (bool, error) { return false, nil }
func (r *lineTestRepo) ClaimAlert(context.Context, *DedicatedLine) (bool, error) {
	if r.claimed {
		return false, nil
	}
	r.claimed = true
	return true, nil
}
func (r *lineTestRepo) MarkAlerted(context.Context, *DedicatedLine) error {
	r.notified = true
	return nil
}

type lineTestUsers struct{ UserRepository }

func (lineTestUsers) GetFirstAdmin(context.Context) (*User, error) {
	return &User{Email: "admin@example.test"}, nil
}

type lineTestCrypt struct{}

func (lineTestCrypt) Encrypt(key string) (string, error) { return "encrypted:" + key, nil }
func (lineTestCrypt) Decrypt(key string) (string, error) {
	return strings.TrimPrefix(key, "encrypted:"), nil
}

type lineTestTransport func(*http.Request) (*http.Response, error)

func (f lineTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestDedicatedLineConfigurationAndIsolation(t *testing.T) {
	ctx := context.Background()
	r := &lineTestRepo{}
	calls := 0
	s := DedicatedLineService{repo: r, crypt: lineTestCrypt{}, client: &http.Client{Transport: lineTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "https://line.example/api/usage/token/", req.URL.String())
		require.Equal(t, "Bearer demo-line-1234", req.Header.Get("Authorization"))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sampleTokenQuota))}, nil
	})}}
	input := LineInput{LineSettings: LineSettings{Name: "A", Model: "M", Endpoint: "https://line.example/v1", Cost: decimal.NewFromInt(2), Sale: decimal.NewFromInt(3)}, Key: "demo-line-1234"}
	preview, err := s.Configure(ctx, 42, input, false)
	require.NoError(t, err)
	require.Nil(t, r.line)
	require.Equal(t, "11.4", preview.Remaining.String())
	_, err = s.Configure(ctx, 42, input, true)
	require.NoError(t, err)
	require.Equal(t, "1234", r.line.KeyTail)
	require.NotEqual(t, input.Key, r.line.EncryptedKey)
	input.Key = ""
	_, err = s.Configure(ctx, 42, input, false)
	require.NoError(t, err)
	input.Endpoint = "https://other.example"
	_, err = s.Configure(ctx, 42, input, false)
	require.ErrorIs(t, err, errLineConfig)
	require.Equal(t, 3, calls)
	for _, endpoint := range []string{"http://line.example", "https://name@line.example", "https://line.example/?key=value", "https://line.example/private", "https://localhost"} {
		_, err = lineEndpoint(endpoint)
		require.ErrorIs(t, err, errLineConfig)
	}
	other, err := s.Mine(ctx, 43)
	require.NoError(t, err)
	require.Nil(t, other)
	r.line.Enabled = false
	disabled, err := s.Mine(ctx, 42)
	require.NoError(t, err)
	require.Nil(t, disabled)
	require.Equal(t, 3, calls)
}

func TestDedicatedLineExhaustionMail(t *testing.T) {
	now := time.Now()
	r := &lineTestRepo{line: &DedicatedLine{UserID: 9, Enabled: true, CheckedAt: &now, KeyTail: "1234", LineSettings: LineSettings{Name: "<example>"}}}
	mails := 0
	s := DedicatedLineService{repo: r, users: &UserService{userRepo: lineTestUsers{}}, sendEmail: func(_ context.Context, to, subject, body string) error {
		require.Equal(t, "admin@example.test", to)
		require.Contains(t, subject, "已用尽")
		require.Contains(t, body, "1234")
		require.Contains(t, body, "&lt;example&gt;")
		mails++
		if mails == 1 {
			return errors.New("mail unavailable")
		}
		return nil
	}}
	ctx := context.Background()
	r.line.Failed = true
	require.NoError(t, s.monitor(ctx, 9))
	require.Zero(t, mails)
	r.line.Failed = false
	r.line.ExhaustedAt = &now
	require.Error(t, s.monitor(ctx, 9))
	require.False(t, r.notified)
	r.claimed = false    // simulate expiry of the failed delivery lease
	r.line.Failed = true // later query failure must not erase confirmed exhaustion
	require.NoError(t, s.monitor(ctx, 9))
	require.True(t, r.notified)
	require.NoError(t, s.monitor(ctx, 9))
	require.Equal(t, 2, mails)
}
