package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	apperrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
	"golang.org/x/sync/errgroup"
)

const DedicatedLineUnitsPerDollar = 500000

var (
	ErrLineUnavailable = apperrors.NotFound("LINE_NOT_FOUND", "专线未开通")
	ErrLineChanged     = apperrors.Conflict("LINE_CHANGED", "专线配置、余额或转移状态已变化，请刷新后重试")
	ErrLinePending     = apperrors.Conflict("LINE_PENDING", "存在待处理的专线转移申请，请先处理")
	ErrLineDuplicate   = apperrors.Conflict("LINE_DUPLICATE", "此 Key 已绑定其他专线")
	errLineQuery       = apperrors.ServiceUnavailable("LINE_QUERY_FAILED", "专线查询失败，请检查地址、Key 和额度接口")
	errLineConfig      = apperrors.BadRequest("LINE_INVALID", "请检查专线名称、HTTPS 地址、Key、额度接口和单价")
)

type DedicatedLineRepository interface {
	LineUsageRepository
	Get(context.Context, int64) (*DedicatedLine, error)
	List(context.Context, int64) ([]*DedicatedLine, error)
	Save(context.Context, *DedicatedLine) error
	Disable(context.Context, int64, int64, int64) error
	Due(context.Context) ([]int64, error)
	ClaimCheck(context.Context, *DedicatedLine) (bool, error)
	RecordCheck(context.Context, *DedicatedLine, *LineQuota) error
	ClaimAlert(context.Context, *DedicatedLine) (bool, error)
	MarkAlerted(context.Context, *DedicatedLine) error
	LineNotifyUser(context.Context, int64) (*User, error)
	ClaimUserAlert(context.Context, *DedicatedLine, string, decimal.Decimal) (int64, error)
	MarkUserAlerted(context.Context, int64) error
	Freeze(context.Context, int64, int64, int64, decimal.Decimal) error
	DueTransferNotifications(context.Context) ([]LineTransfer, error)
	ClaimTransferNotification(context.Context, int64) (bool, error)
	MarkTransferNotified(context.Context, int64) error
	Resolve(context.Context, int64, int64, bool) (int64, error)
	Pending(context.Context) ([]LineTransfer, error)
	RecordRunpayBilling(context.Context, int64, int64, time.Time) (*DedicatedLineBill, error)
	UnpaidRunpayBillsByKey(context.Context, int64) ([]RunpayKeyBills, error)
	ListUserRunpayBills(context.Context, int64, UserRunpayBillQuery) (UserRunpayBillPage, error)
	ListRunpayBills(context.Context, int64, int, int) (DedicatedLineBillPage, error)
	SettleRunpayBill(context.Context, int64, int64, int64, int64) error
	DueRunpayBillNotifications(context.Context) ([]DedicatedLineBill, error)
	ClaimRunpayBillNotification(context.Context, int64, string) (bool, error)
	MarkRunpayBillNotified(context.Context, int64, string) error
}

type LineSettings struct {
	SettlementMethod string           `json:"settlement_method"`
	ModelPrices      []LineModelPrice `json:"model_prices"`
	Name             string           `json:"name"`
	Endpoint         string           `json:"endpoint"`
	Cost             decimal.Decimal  `json:"cost_price"`
	Sale             decimal.Decimal  `json:"sale_price"`
	BillingMode      string           `json:"billing_mode"`
	SettlementCycle  string           `json:"settlement_cycle"`
	Revision         int64            `json:"revision"`
}

type LineInput struct {
	LineSettings
	LineID int64  `json:"line_id"`
	Key    string `json:"key"`
}

type LineQuota struct {
	Granted   int64 `json:"granted"`
	Used      int64 `json:"used"`
	Available int64 `json:"available"`
	Unlimited bool  `json:"unlimited"`
}

type LineTransfer struct {
	ID          int64           `json:"id"`
	UserID      int64           `json:"user_id,omitempty"`
	Email       string          `json:"email,omitempty"`
	Name        string          `json:"name,omitempty"`
	KeyTail     string          `json:"key_tail,omitempty"`
	Amount      decimal.Decimal `json:"amount"`
	CostUnits   int64           `json:"cost_units,omitempty,string"`
	Status      string          `json:"status"`
	CreatedAt   time.Time       `json:"created_at"`
	ProcessedAt *time.Time      `json:"processed_at,omitempty"`
}

// Internal storage only. Never send the upstream result or the configuration
// object to a customer, even for diagnostics.
type DedicatedLine struct {
	LineSettings
	ID, UserID                       int64
	EncryptedKey, KeyDigest, KeyTail string
	Enabled, Failed                  bool
	Quota                            LineQuota
	BillingPeriodStart               *time.Time
	BillingPeriodUsed                int64
	BillingCost                      decimal.Decimal
	BillingSale                      decimal.Decimal
	RecordAmount                     decimal.Decimal
	RecordCount                      int64
	RecordUpdatedAt                  *time.Time
	CheckedAt, ExhaustedAt           *time.Time
	Latest                           *LineTransfer
	Balance                          decimal.Decimal
}

type LineAdminView struct {
	LineSettings
	ID      int64  `json:"id"`
	KeyTail string `json:"key_tail"`
	Enabled bool   `json:"enabled"`
	Pending bool   `json:"pending"`
}

type LineSaleQuota struct {
	Total     decimal.Decimal `json:"total"`
	Used      decimal.Decimal `json:"used"`
	Remaining decimal.Decimal `json:"remaining"`
	Unlimited bool            `json:"unlimited"`
}

type LineUserView struct {
	SettlementMethod string               `json:"settlement_method,omitempty"`
	ModelPrices      []LineUserModelPrice `json:"model_prices,omitempty"`
	UsageCount       *int64               `json:"usage_count,omitempty"`
	ID               int64                `json:"id"`
	Name             string               `json:"name"`
	KeyTail          string               `json:"key_tail,omitempty"`
	SalePrice        decimal.Decimal      `json:"sale_price"`
	Estimated        *decimal.Decimal     `json:"estimated_count,omitempty"`
	BillingMode      string               `json:"billing_mode,omitempty"`
	SettlementCycle  string               `json:"settlement_cycle,omitempty"`
	UsedAmount       *decimal.Decimal     `json:"used_amount,omitempty"`
	GeneratedCount   *decimal.Decimal     `json:"generated_count,omitempty"`
	Revision         int64                `json:"revision"`
	Quota            *LineSaleQuota       `json:"quota,omitempty"`
	CheckedAt        *time.Time           `json:"checked_at,omitempty"`
	Failed           bool                 `json:"failed"`
	Balance          *decimal.Decimal     `json:"balance,omitempty"`
	Latest           *LineTransfer        `json:"latest,omitempty"`
}

type LinePreview struct {
	LineSaleQuota
	KeyTail       string          `json:"key_tail"`
	CostRemaining decimal.Decimal `json:"cost_remaining"`
}

// SaleAmount is the USD amount shown to the customer for this key.
func (l *DedicatedLine) SaleAmount(units int64) decimal.Decimal {
	return decimal.NewFromInt(units).Mul(l.Sale).DivRound(l.Cost.Mul(decimal.NewFromInt(DedicatedLineUnitsPerDollar)), 8)
}

func (l *DedicatedLine) saleQuota() LineSaleQuota {
	q := l.Quota
	return LineSaleQuota{Total: l.SaleAmount(q.Granted), Used: l.SaleAmount(q.Used), Remaining: l.SaleAmount(q.Available), Unlimited: q.Unlimited}
}

func (l *DedicatedLine) userView() *LineUserView {
	if l == nil || !l.Enabled {
		return nil
	}
	if l.BillingMode == DedicatedLineBillingRunpay {
		return l.runpayUserView(time.Now())
	}
	balance := l.Balance
	v := &LineUserView{ID: l.ID, Name: l.Name, KeyTail: l.KeyTail, SalePrice: l.Sale, Revision: l.Revision, Balance: &balance, CheckedAt: l.CheckedAt, Failed: l.Failed, ModelPrices: l.userModelPrices()}
	if l.CheckedAt != nil {
		q := l.saleQuota()
		v.Quota = &q
		if !l.Quota.Unlimited {
			// Equivalent to remaining retail credit / retail unit price, using
			// unrounded quota so rounding cannot add a whole image.
			count, _ := decimal.NewFromInt(l.Quota.Available).QuoRem(l.Cost.Mul(decimal.NewFromInt(DedicatedLineUnitsPerDollar)), 0)
			v.Estimated = &count
		}
	}
	if t := l.Latest; t != nil {
		v.Latest = &LineTransfer{ID: t.ID, Status: t.Status, Amount: t.Amount, CreatedAt: t.CreatedAt, ProcessedAt: t.ProcessedAt}
	}
	return v
}

type DedicatedLineService struct {
	usage              lineUsageJobs
	repo               DedicatedLineRepository
	crypt              SecretEncryptor
	users              *UserService
	settings           SettingRepository
	balanceNotify      *BalanceNotifyService
	sendEmail          func(context.Context, string, string, string) error
	client             *http.Client
	cancel             context.CancelFunc
	done               chan struct{}
	transferNotifyDone chan struct{}
	transferNotifyWake chan struct{}
}

func ProvideDedicatedLineService(repo DedicatedLineRepository, crypt SecretEncryptor, users *UserService, email *EmailService, balanceNotify *BalanceNotifyService) *DedicatedLineService {
	client := newSSRFSafeHTTPClient(8 * time.Second)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ctx, cancel := context.WithCancel(context.Background())
	s := &DedicatedLineService{
		usage: lineUsageJobs{ctx: ctx},
		repo:  repo, crypt: crypt, users: users, settings: email.settingRepo, sendEmail: email.SendEmail, balanceNotify: balanceNotify,
		client: client, cancel: cancel, done: make(chan struct{}),
		transferNotifyDone: make(chan struct{}), transferNotifyWake: make(chan struct{}, 1),
	}
	go s.run(ctx)
	go s.runTransferNotifications(ctx)
	return s
}

func (s *DedicatedLineService) Stop() {
	s.cancel()
	s.usage.stop()
	<-s.done
	<-s.transferNotifyDone
}

func (s *DedicatedLineService) Admin(ctx context.Context, userID int64) ([]LineAdminView, error) {
	lines, err := s.repo.List(ctx, userID)
	if err != nil {
		return nil, err
	}
	views := make([]LineAdminView, 0, len(lines))
	for _, l := range lines {
		views = append(views, LineAdminView{LineSettings: l.LineSettings, ID: l.ID, KeyTail: l.KeyTail, Enabled: l.Enabled, Pending: l.Latest != nil && l.Latest.Status == "pending"})
	}
	return views, nil
}

func (s *DedicatedLineService) Disable(ctx context.Context, userID, lineID, revision int64) error {
	return s.repo.Disable(ctx, userID, lineID, revision)
}

func lineEndpoint(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || isBlockedHostname(u.Hostname()) {
		return "", errLineConfig
	}
	switch strings.TrimRight(u.Path, "/") {
	case "", "/v1", "/v1/models", "/api/usage/token":
	default:
		return "", errLineConfig
	}
	u.Path = "/api/usage/token/"
	u.RawPath = ""
	return u.String(), nil
}

func (s *DedicatedLineService) prepareLine(ctx context.Context, userID int64, in LineInput) (*DedicatedLine, error) {
	in.Key = strings.TrimSpace(in.Key)
	if in.LineID < 0 || len(in.Endpoint) > 1024 {
		return nil, errLineConfig
	}
	ep, err := lineEndpoint(in.Endpoint)
	if err != nil {
		return nil, err
	}
	in.Endpoint = ep
	var old *DedicatedLine
	if in.LineID > 0 {
		old, err = s.repo.Get(ctx, in.LineID)
		if err != nil {
			return nil, err
		}
		if old == nil || old.UserID != userID {
			return nil, ErrLineUnavailable
		}
	}
	if in.BillingMode == "" {
		if old != nil && old.BillingMode != "" {
			in.BillingMode = old.BillingMode
		} else {
			in.BillingMode = DedicatedLineBillingQuota
		}
	}
	if in.SettlementCycle == "" {
		if old != nil && old.SettlementCycle != "" {
			in.SettlementCycle = old.SettlementCycle
		} else {
			in.SettlementCycle = DedicatedLineSettlementDaily
		}
	}
	if (old == nil && in.Revision != 0) || (old != nil && in.Revision != old.Revision) {
		return nil, ErrLineChanged
	}
	if in.SettlementMethod == "" {
		in.SettlementMethod = LineMethodQuota
		if old != nil && old.BillsFromRecords() && in.BillingMode == DedicatedLineBillingRunpay {
			in.SettlementMethod = LineMethodRecords
		}
	}
	if in.SettlementMethod != LineMethodQuota && (in.SettlementMethod != LineMethodRecords || in.BillingMode != DedicatedLineBillingRunpay) {
		return nil, errLineConfig
	}
	if !validDedicatedLineBillingMode(in.BillingMode) || !validDedicatedLineSettlementCycle(in.SettlementCycle) {
		return nil, errLineConfig
	}
	l := &DedicatedLine{LineSettings: in.LineSettings, ID: in.LineID, UserID: userID, Enabled: true}
	if in.Key == "" {
		// A stored key must never be forwarded to a new origin on an edit/test.
		if old == nil || old.Endpoint != ep {
			return nil, errLineConfig
		}
		l.EncryptedKey, l.KeyTail, l.KeyDigest = old.EncryptedKey, old.KeyTail, old.KeyDigest
		if in.ModelPrices == nil {
			l.ModelPrices = old.ModelPrices
		}
	} else {
		if len(in.Key) < 8 || len(in.Key) > 1024 || !isASCIIKey(in.Key) {
			return nil, errLineConfig
		}
		l.KeyTail = in.Key[len(in.Key)-4:]
		sum := sha256.Sum256([]byte(in.Key))
		l.KeyDigest = hex.EncodeToString(sum[:])
		l.EncryptedKey, err = s.crypt.Encrypt(in.Key)
		if err != nil {
			return nil, err
		}
	}
	return l, nil
}

func (s *DedicatedLineService) Configure(ctx context.Context, userID int64, in LineInput, save bool) (*LinePreview, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 80 || !validLinePrice(in.Cost) || !validLinePrice(in.Sale) {
		return nil, errLineConfig
	}
	l, err := s.prepareLine(ctx, userID, in)
	if err != nil {
		return nil, err
	}
	if err = l.validateModelPrices(); err != nil {
		return nil, err
	}
	q, err := s.query(ctx, l)
	if err != nil {
		return nil, err
	}
	l.Quota = *q
	if save {
		if err = s.repo.Save(ctx, l); err != nil {
			return nil, err
		}
	}
	return &LinePreview{LineSaleQuota: l.saleQuota(), KeyTail: l.KeyTail, CostRemaining: decimal.NewFromInt(q.Available).Div(decimal.NewFromInt(DedicatedLineUnitsPerDollar))}, nil
}

func isASCIIKey(key string) bool {
	for _, c := range key {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

// The provider also returns data.user_quota. Intentionally do not decode it.
func decodeLineQuota(r io.Reader) (*LineQuota, error) {
	var result struct {
		Success *bool `json:"success"`
		Code    *bool `json:"code"`
		Data    struct {
			Object    string `json:"object"`
			Granted   *int64 `json:"total_granted"`
			Used      *int64 `json:"total_used"`
			Available *int64 `json:"total_available"`
			Unlimited *bool  `json:"unlimited_quota"`
		} `json:"data"`
	}
	data, err := io.ReadAll(io.LimitReader(r, 65537))
	if err != nil || len(data) > 65536 || json.Unmarshal(data, &result) != nil {
		return nil, errLineQuery
	}
	validEnvelope := result.Success != nil && *result.Success
	if result.Success == nil {
		validEnvelope = result.Code != nil && *result.Code && result.Data.Object == "token_usage"
	}
	if !validEnvelope {
		return nil, errLineQuery
	}
	d := result.Data
	if d.Unlimited == nil || d.Used == nil || *d.Used < 0 {
		return nil, errLineQuery
	}
	if *d.Unlimited {
		return &LineQuota{Unlimited: true, Used: *d.Used}, nil
	}
	if d.Granted == nil || d.Available == nil || *d.Granted < 0 || *d.Available > *d.Granted {
		return nil, errLineQuery
	}
	available := *d.Available
	if available < 0 {
		available = 0
	}
	return &LineQuota{Granted: *d.Granted, Used: *d.Used, Available: available}, nil
}

func (s *DedicatedLineService) query(ctx context.Context, l *DedicatedLine) (*LineQuota, error) {
	key, err := s.crypt.Decrypt(l.EncryptedKey)
	if err != nil {
		return nil, errLineQuery
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.Endpoint, nil)
	if err != nil {
		return nil, errLineQuery
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := s.client.Do(req)
	if err != nil {
		return nil, errLineQuery
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, errLineQuery
	}
	return decodeLineQuota(res.Body)
}

func (s *DedicatedLineService) Mine(ctx context.Context, userID int64) ([]LineUserView, error) {
	lines, err := s.repo.List(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, l := range lines {
		if !l.Enabled {
			continue
		}
		// A shared database claim coalesces dashboard refreshes and background checks.
		if l.CheckedAt == nil || time.Since(*l.CheckedAt) > 30*time.Second {
			if err = s.refresh(ctx, l); err != nil && !errors.Is(err, errLineQuery) {
				return nil, err
			}
		}
	}
	lines, err = s.repo.List(ctx, userID)
	if err != nil {
		return nil, err
	}
	views := make([]LineUserView, 0, len(lines))
	for _, l := range lines {
		if !l.Enabled {
			continue
		}
		if view := l.userView(); view != nil {
			views = append(views, *view)
		}
	}
	return views, nil
}

func (s *DedicatedLineService) refresh(ctx context.Context, l *DedicatedLine) error {
	if l.BillsFromRecords() {
		return nil
	}
	claimed, err := s.repo.ClaimCheck(ctx, l)
	if err != nil || !claimed {
		return err
	}
	q, queryErr := s.query(ctx, l)
	// Close a due period before recording this observation. The upstream only
	// exposes cumulative usage, so an observation taken after the boundary
	// belongs to the new period and must not be folded into the period being
	// closed.
	if queryErr == nil && l.BillingMode == DedicatedLineBillingRunpay {
		if _, err = s.repo.RecordRunpayBilling(ctx, l.ID, l.Revision, time.Now()); err != nil {
			return err
		}
	}
	if err = s.repo.RecordCheck(ctx, l, q); err != nil {
		return err
	}
	return queryErr
}

func (s *DedicatedLineService) BillingSummary(ctx context.Context, userID int64) (DedicatedLineBillingSummary, error) {
	groups, err := s.repo.UnpaidRunpayBillsByKey(ctx, userID)
	if err != nil {
		return DedicatedLineBillingSummary{}, err
	}
	lines, err := s.repo.List(ctx, userID)
	if err != nil {
		return DedicatedLineBillingSummary{}, err
	}
	summary := DedicatedLineBillingSummary{ByLine: make(map[int64]RunpayLineCount), HasRunpay: len(groups) > 0}
	active := make(map[int64]*DedicatedLine)
	for _, line := range lines {
		if line.BillingMode != DedicatedLineBillingRunpay {
			continue
		}
		summary.HasRunpay = true
		if line.Enabled {
			active[line.ID] = line
			summary.ByLine[line.ID] = RunpayLineCount{Revision: line.Revision}
		}
	}
	for _, group := range groups {
		summary.UnpaidPeriods += group.UnpaidPeriods
		// A replacement key can reuse the line ID and even the same four-character tail.
		line := active[group.LineID]
		if line == nil || line.KeyDigest != group.KeyDigest {
			summary.PreviousKeys = append(summary.PreviousKeys, group)
			continue
		}
		summary.ByLine[line.ID] = RunpayLineCount{Revision: line.Revision, UnpaidPeriods: group.UnpaidPeriods}
	}
	return summary, nil
}

func (s *DedicatedLineService) UserRunpayBills(ctx context.Context, userID int64, q UserRunpayBillQuery) (UserRunpayBillPage, error) {
	current := q.Revision > 0 && q.AnchorBillID == 0
	previous := q.AnchorBillID > 0 && q.Revision == 0
	if userID <= 0 || q.LineID <= 0 || (!current && !previous) || (q.Status != "unpaid" && q.Status != "paid") ||
		q.Page < 1 || q.Page > 1<<31-1 || q.PageSize < 1 || q.PageSize > 100 {
		return UserRunpayBillPage{}, apperrors.BadRequest("LINE_BILL_QUERY_INVALID", "账单查询参数无效")
	}
	return s.repo.ListUserRunpayBills(ctx, userID, q)
}

func (s *DedicatedLineService) RunpayBills(ctx context.Context, userID int64, page, pageSize int) (DedicatedLineBillPage, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}
	return s.repo.ListRunpayBills(ctx, userID, page, pageSize)
}

func (s *DedicatedLineService) SettleRunpayBill(ctx context.Context, userID, billID, adminID, expectedCount int64) error {
	if userID < 1 || billID < 1 || adminID < 1 || expectedCount < 0 {
		return ErrLineChanged
	}
	return s.repo.SettleRunpayBill(ctx, userID, billID, adminID, expectedCount)
}

func (s *DedicatedLineService) Transfer(ctx context.Context, userID, lineID, revision int64, amount decimal.Decimal) error {
	if lineID <= 0 || revision <= 0 || !amount.IsPositive() || amount.Exponent() < -8 || amount.Exponent() > 11 {
		return ErrLineChanged
	}
	if err := s.repo.Freeze(ctx, userID, lineID, revision, amount); err != nil {
		return err
	}
	s.invalidate(ctx, userID)
	select {
	case s.transferNotifyWake <- struct{}{}:
	default:
	}
	return nil
}

func (s *DedicatedLineService) notifyTransferRequest(ctx context.Context, transfer *LineTransfer) error {
	if transfer == nil {
		return nil
	}
	notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	claimed, err := s.repo.ClaimTransferNotification(notifyCtx, transfer.ID)
	if err != nil || !claimed {
		return err
	}
	if err = s.sendLineAlert(notifyCtx, transferAlertMail(transfer)); err != nil {
		return err
	}
	// SMTP can finish after the lookup deadline. Record acceptance with a fresh deadline.
	markCtx, markCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer markCancel()
	return s.repo.MarkTransferNotified(markCtx, transfer.ID)
}

func (s *DedicatedLineService) processTransferNotifications(ctx context.Context) {
	transfers, err := s.repo.DueTransferNotifications(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("list pending dedicated line transfer notifications", "error", err)
		}
		return
	}
	var batch errgroup.Group
	batch.SetLimit(4)
	for _, transfer := range transfers {
		if ctx.Err() != nil {
			break
		}
		transfer := transfer
		batch.Go(func() error {
			if err := s.notifyTransferRequest(ctx, &transfer); err != nil && ctx.Err() == nil {
				slog.Warn("dedicated line transfer notification failed", "transfer_id", transfer.ID, "user_id", transfer.UserID, "error", err)
			}
			return nil
		})
	}
	_ = batch.Wait()
}

func (s *DedicatedLineService) Pending(ctx context.Context) ([]LineTransfer, error) {
	return s.repo.Pending(ctx)
}

func (s *DedicatedLineService) Resolve(ctx context.Context, id, adminID int64, complete bool) error {
	userID, err := s.repo.Resolve(ctx, id, adminID, complete)
	if err != nil {
		return err
	}
	s.invalidate(ctx, userID)
	return nil
}

func (s *DedicatedLineService) invalidate(ctx context.Context, id int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if s.users.billingCache != nil {
		if err := s.users.billingCache.InvalidateUserBalance(ctx, id); err != nil {
			slog.Error("dedicated line balance cache invalidation failed", "user_id", id, "error", err)
		}
	}
	if s.users.authCacheInvalidator != nil {
		s.users.authCacheInvalidator.InvalidateAuthCacheByUserID(ctx, id)
	}
}
