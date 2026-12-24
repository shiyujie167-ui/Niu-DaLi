package model

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

var (
	ErrUSDInsufficient = errors.New("insufficient USD balance")
	ErrUSDConflict     = errors.New("USD account version or journal reference conflict")
	ErrUSDInvalid      = errors.New("invalid USD account or journal input")
)

// A row permanently selects USD billing. An empty rate map disables spending;
// it must never send a user back to legacy quota. Amounts are integer quota
// units. Balance is available to spend; Held is the sum of outstanding holds.
type USDAccount struct {
	PriceVersion string         `json:"price_version" gorm:"size:128;not null;default:''"`
	UserID       int            `json:"user_id" gorm:"primaryKey;autoIncrement:false"`
	Balance      int64          `json:"balance" gorm:"not null"`
	Held         int64          `json:"-" gorm:"not null"`
	Version      int            `json:"version" gorm:"not null"`
	Rates        map[string]int `json:"rates" gorm:"serializer:json;type:text;not null"`
}

// USDDraft holds the rates and confirmed credits of a customer who still pays
// from the original wallet. Keep it out of usd_accounts: releases without
// drafts treat every row there as in use, so neither a rolling deploy nor a
// rollback may find a prepared customer in that table.
type USDDraft struct {
	USDAccount
}

type USDQuote struct {
	TokenID      int    `json:"-"`
	Group        string `json:"group" gorm:"column:billing_group;size:64"`
	Model        string `json:"model" gorm:"size:256"`
	RateBPS      int    `json:"rate_bps" gorm:"column:rate_bps"`
	Version      int    `json:"version"`
	PriceVersion string `json:"price_version" gorm:"size:128"`
}

// USDEntry is append-only, except that a USDReprice replaces the amount and
// rate of a charge. Amount records the full hold, charge or credit; Delta is
// the signed change to available balance, including any released hold.
type USDEntry struct {
	ListUSD   string `json:"list_usd,omitempty" gorm:"size:64"`
	ID        int    `json:"id" gorm:"primaryKey;index:,composite:history,priority:2"`
	UserID    int    `json:"user_id" gorm:"not null;index:,composite:history,priority:1;index:,composite:kind,priority:1"`
	Kind      string `json:"kind" gorm:"size:8;not null;index:,composite:kind,priority:2"`
	Reference string `json:"reference" gorm:"size:128;not null"`
	Amount    int64  `json:"amount" gorm:"not null"`
	Delta     int64  `json:"delta" gorm:"not null"`
	Balance   int64  `json:"balance" gorm:"not null"`
	CreatedAt int64  `json:"created_at" gorm:"autoCreateTime;index"`
	USDQuote
	JournalKey string `json:"-" gorm:"size:64;not null;uniqueIndex:,composite:journal,priority:1"`
	Revision   int    `json:"-" gorm:"not null;uniqueIndex:,composite:journal,priority:2"`
}

func GetUSDAccount(userID int) (*USDAccount, error) {
	if userID <= 0 {
		return nil, ErrUSDInvalid
	}
	var account USDAccount
	result := DB.Where("user_id = ?", userID).Find(&account)
	if result.Error != nil || result.RowsAffected == 0 {
		return nil, result.Error
	}
	return &account, nil
}

func GetUSDDraft(userID int) (*USDDraft, error) {
	if userID <= 0 {
		return nil, ErrUSDInvalid
	}
	var draft USDDraft
	result := DB.Where("user_id = ?", userID).Find(&draft)
	if result.Error != nil || result.RowsAffected == 0 {
		return nil, result.Error
	}
	return &draft, nil
}

// USDWallet is what a customer can still spend and has spent so far.
type USDWallet struct {
	UserID  int
	Balance int64
	Spent   int64
}

// USDWallets returns the wallets of those of the given users who pay in USD.
// Spent follows from the credits, which stay few, instead of adding up every
// charge. One statement reads both, so a charge in between cannot skew it.
func USDWallets(userIDs []int) (map[int]USDWallet, error) {
	wallets := make(map[int]USDWallet)
	if len(userIDs) == 0 {
		return wallets, nil
	}
	accounts := DB.Model(&USDAccount{}).Select("user_id AS account_id, balance, held").Where("user_id IN ?", userIDs)
	credits := DB.Model(&USDEntry{}).Select("COALESCE(SUM(amount), 0)").Where("user_id = account_id AND kind = ?", "credit")
	var rows []USDWallet
	err := DB.Table("(?) AS accounts", accounts).
		Select("account_id AS user_id, balance, (?) - balance - held AS spent", credits).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		wallets[row.UserID] = row
	}
	return wallets, nil
}

// Keep an already-issued Redis identity from becoming authority for a new
// debit. Read current metadata, never replace an in-flight token counter
// with a snapshot. An unavailable database is not a valid token.
func USDTokenActive(userID, tokenID int, key string) bool {
	if userID <= 0 || tokenID <= 0 || key == "" {
		return false
	}
	var token Token
	r := DB.Select([]string{"Id", "Key", "Status", "ExpiredTime"}).Where("id = ? AND user_id = ?", tokenID, userID).Find(&token)
	if r.Error != nil {
		return false
	}
	if r.RowsAffected != 1 || token.Key != key || token.Status != common.TokenStatusEnabled || (token.ExpiredTime != -1 && token.ExpiredTime <= common.GetTimestamp()) {
		// Best effort: even if Redis fails the request is denied above the wallet.
		if common.RedisEnabled && common.RDB != nil && !common.BatchUpdateEnabled {
			if err := invalidateTokenCacheForMutation(key); err != nil {
				common.SysError(common.LogText("failed to invalidate stale USD token cache"))
			}
		}
		return false
	}
	return true
}

// Zero-amount authorizations also stay open until an explicit terminal row.
// A zero held balance by itself is not proof that a rollback is safe.
func USDOpenReservations(userID int) (int64, error) {
	if userID <= 0 {
		return 0, ErrUSDInvalid
	}
	latest := DB.Model(&USDEntry{}).Select("MAX(id)").Where("user_id = ?", userID).Group("journal_key")
	var count int64
	err := DB.Model(&USDEntry{}).Where("user_id = ? AND kind = ? AND id IN (?)", userID, "reserve", latest).Count(&count).Error
	return count, err
}

// ExpiredUSDHolds returns the holds last authorized in [since, before) that
// still have no terminal entry.
func ExpiredUSDHolds(since, before int64) ([]USDEntry, error) {
	latest := DB.Model(&USDEntry{}).Select("MAX(id)").Where("created_at >= ?", since).Group("journal_key")
	var holds []USDEntry
	err := DB.Where("kind = ? AND created_at >= ? AND created_at < ? AND id IN (?)", "reserve", since, before, latest).Order("id").Find(&holds).Error
	return holds, err
}

// USDLoggedCharge returns the charge the usage log calculated for a request.
// The log is written once the answer was delivered, so it tells a finished
// request apart from one that was cut off.
func USDLoggedCharge(userID int, requestID string) (units int64, found bool, err error) {
	var logs []Log
	err = LOG_DB.Select("other").Where("request_id = ? AND user_id = ? AND type = ?", requestID, userID, LogTypeConsume).Limit(1).Find(&logs).Error
	if err != nil || len(logs) == 0 {
		return 0, false, err
	}
	var other struct {
		Units *int64 `json:"usd_calculated_units"`
	}
	if common.UnmarshalJsonStr(logs[0].Other, &other) != nil || other.Units == nil {
		return 0, false, ErrUSDInvalid
	}
	return *other.Units, true, nil
}

func usdUserIDs() (ids []int, err error) {
	err = DB.Model(&USDAccount{}).Pluck("user_id", &ids).Error
	return ids, err
}

// loggedUSD narrows logs to the consume logs of these customers and returns the
// SQL that adds up the USD charges in them. Their logs have a zero quota; the
// charge is only in the metadata.
func loggedUSD(logs *gorm.DB, usdUsers []int) (charged *gorm.DB, units string) {
	logs = logs.Where("type = ? AND quota = 0 AND user_id IN ?", LogTypeConsume, usdUsers)
	const marked = `other LIKE '%"usd_calculated_units":%'`
	switch common.LogDatabaseType() {
	case common.DatabaseTypePostgreSQL:
		// A busy customer writes 100,000 such logs a day. Cutting out the text
		// takes a fraction of the time of LIKE or of parsing the JSON.
		return logs, `COALESCE(SUM(NULLIF(RTRIM(SPLIT_PART(SPLIT_PART(other, '"usd_calculated_units":', 2), ',', 1), '} '), '')::bigint), 0)`
	case common.DatabaseTypeClickHouse:
		return logs.Where(marked), "COALESCE(SUM(JSONExtractInt(other, 'usd_calculated_units')), 0)"
	default: // MySQL and SQLite. MySQL adds up JSON numbers as floats, so cast first.
		return logs.Where(marked), "COALESCE(SUM(CAST(JSON_EXTRACT(other, '$.usd_calculated_units') AS SIGNED)), 0)"
	}
}

func sumLoggedUSD(logs *gorm.DB, usdUsers []int) (total int64, err error) {
	logs, units := loggedUSD(logs, usdUsers)
	err = logs.Select(units).Scan(&total).Error
	return total, err
}

// CloseUSDHold ends a hold nobody else will: it posts the logged charge, or
// refunds the hold when there is none. Only one of several nodes doing this at
// once sees closed and may adjust the token.
func CloseUSDHold(hold USDEntry, charge int64, charged bool) (closed bool, err error) {
	entry := USDEntry{UserID: hold.UserID, Reference: hold.Reference, Kind: "refund"}
	if charged {
		entry.Kind, entry.Amount, entry.USDQuote = "settle", charge, hold.USDQuote
	}
	account, err := postUSD(entry, false)
	return account != nil, err
}

// PrepareUSDRollback validates a previously paused account. Never report
// ready just because its available funds have not moved: an operation
// estimated at zero can still settle a nonzero amount. A caller must freeze
// new enrollment/credits on all writers before initiating a fleet rollback.
func PrepareUSDRollback(userID int) error {
	if userID <= 0 {
		return ErrUSDInvalid
	}
	a, err := GetUSDAccount(userID)
	if err != nil {
		return err
	}
	if a == nil || len(a.Rates) != 0 || a.Held != 0 || common.BatchUpdateEnabled {
		return ErrUSDConflict
	}
	n, err := USDOpenReservations(userID)
	if err != nil {
		return err
	}
	if n != 0 {
		return ErrUSDConflict
	}
	credit, charged, err := USDAccountTotals(userID)
	if err != nil {
		return err
	}
	if credit-charged != a.Balance {
		return ErrUSDConflict
	}
	if common.RedisEnabled && common.RDB == nil {
		return ErrUSDConflict
	}
	if err = InvalidateUserTokensCache(userID); err != nil {
		return err
	}
	if err = invalidateUserCache(userID); err != nil {
		return err
	}
	after, err := GetUSDAccount(userID)
	if err != nil {
		return err
	}
	if after == nil || a.Version != after.Version || len(after.Rates) != 0 || after.Held != 0 || after.Balance != a.Balance {
		return ErrUSDConflict
	}
	return nil
}

func validUSDLabel(s string, limit int) bool {
	return s != "" && len(s) <= limit && strings.TrimSpace(s) == s && !strings.ContainsRune(s, 0) && utf8.ValidString(s)
}

func nextUSDRates(userID, expectedVersion int, rates map[string]int, priceVersion string) (*USDAccount, error) {
	if !validUSDLabel(priceVersion, 128) {
		return nil, ErrUSDInvalid
	}
	if userID <= 0 || expectedVersion < 0 || expectedVersion >= common.MaxQuota || rates == nil {
		return nil, ErrUSDInvalid
	}
	for group, rate := range rates {
		if !validUSDLabel(group, 64) || strings.EqualFold(group, "auto") || rate < 1 || rate > 10000 {
			return nil, ErrUSDInvalid
		}
	}
	// Fit MySQL TEXT even if the server allows truncating writes.
	if data, err := common.Marshal(rates); err != nil || len(data) > 65535 {
		return nil, ErrUSDInvalid
	}
	return &USDAccount{UserID: userID, Version: expectedVersion + 1, Rates: rates, PriceVersion: priceVersion}, nil
}

// lockUSDEnrollment serializes preparing and switching one customer, and
// rejects both once the account is in use.
func lockUSDEnrollment(tx *gorm.DB, userID int) error {
	var user User
	result := lockForUpdate(tx).Select("id", "status").Where("id = ?", userID).Find(&user)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 || user.Status != common.UserStatusEnabled {
		return ErrUSDInvalid
	}
	var count int64
	if err := tx.Model(&USDAccount{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return ErrUSDConflict
	}
	return nil
}

// PrepareUSDAccount creates a draft at version 1 or replaces just its rates
// under optimistic concurrency. The customer's billing does not change.
func PrepareUSDAccount(userID, expectedVersion int, rates map[string]int, priceVersion string) error {
	next, err := nextUSDRates(userID, expectedVersion, rates, priceVersion)
	if err != nil {
		return err
	}
	if len(rates) == 0 {
		return ErrUSDInvalid
	}
	draft := USDDraft{USDAccount: *next}
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := lockUSDEnrollment(tx, userID); err != nil {
			return err
		}
		if expectedVersion == 0 {
			var count int64
			if err := tx.Model(&USDDraft{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
				return err
			}
			if count != 0 {
				return ErrUSDConflict
			}
			return tx.Create(&draft).Error
		}
		result := tx.Model(&USDDraft{}).Where("user_id = ? AND version = ?", userID, expectedVersion).
			Select("Rates", "Version", "PriceVersion").Updates(&draft)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrUSDConflict
		}
		return nil
	})
}

// ActivateUSDAccount moves a funded draft into use, which permanently selects
// USD billing. Without a balance or with outdated prices every request of the
// customer would be rejected, so neither may be switched.
func ActivateUSDAccount(userID, expectedVersion int, priceVersion string) error {
	if userID <= 0 || expectedVersion <= 0 || !validUSDLabel(priceVersion, 128) {
		return ErrUSDInvalid
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := lockUSDEnrollment(tx, userID); err != nil {
			return err
		}
		// The lock keeps a concurrent credit from landing on the removed draft.
		var draft USDDraft
		result := lockForUpdate(tx).Where("user_id = ?", userID).Find(&draft)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 || draft.Version != expectedVersion || draft.PriceVersion != priceVersion || len(draft.Rates) == 0 {
			return ErrUSDConflict
		}
		if draft.Balance <= 0 {
			return ErrUSDInsufficient
		}
		if err := tx.Create(&draft.USDAccount).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ?", userID).Delete(&USDDraft{}).Error
	})
}

// SetUSDRates replaces just the rate map of an account in use under optimistic
// concurrency. Wallet operations do not invalidate quotes.
func SetUSDRates(userID, expectedVersion int, rates map[string]int, priceVersion string) error {
	next, err := nextUSDRates(userID, expectedVersion, rates, priceVersion)
	if err != nil {
		return err
	}
	result := DB.Model(&USDAccount{}).Where("user_id = ? AND version = ?", userID, expectedVersion).
		Select("Rates", "Version", "PriceVersion").Updates(next)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrUSDConflict
	}
	return nil
}

// ListUSDEntries returns the newest entries first, of one kind unless kind is
// empty.
func ListUSDEntries(userID int, kind string, offset, limit int) ([]USDEntry, error) {
	if userID <= 0 || offset < 0 || limit <= 0 {
		return nil, ErrUSDInvalid
	}
	query := DB.Where("user_id = ?", userID)
	if kind != "" {
		query = query.Where("kind = ?", kind)
	}
	var entries []USDEntry
	err := query.Order("id DESC").Offset(offset).Limit(limit).Find(&entries).Error
	return entries, err
}

// USDAccountTotals excludes temporary holds and refunds. A settlement's
// amount is the full cost; its delta only reconciles the outstanding hold.
func USDAccountTotals(userID int) (credits int64, spent int64, err error) {
	if userID <= 0 {
		return 0, 0, ErrUSDInvalid
	}
	var totals []struct {
		Kind  string
		Total int64
	}
	err = DB.Model(&USDEntry{}).Select("kind, SUM(amount) AS total").
		Where("user_id = ? AND kind IN ?", userID, []string{"credit", "settle"}).
		Group("kind").Scan(&totals).Error
	if err != nil {
		return 0, 0, err
	}
	for _, row := range totals {
		switch row.Kind {
		case "credit":
			credits = row.Total
		case "settle":
			spent = row.Total
		}
	}
	return credits, spent, nil
}

// CreditUSD funds the account in use, or the draft of a prepared customer.
func CreditUSD(userID int, amount int64, receipt string) error {
	_, err := postUSD(USDEntry{UserID: userID, Reference: receipt, Kind: "credit", Amount: amount}, false)
	return err
}

// StartUSD rejects a second start even when the quote is identical. A rejected
// start must roll back any token reservation.
func StartUSD(userID int, ref string, total int64, quote USDQuote) error {
	_, err := postUSD(USDEntry{UserID: userID, Reference: ref, Kind: "reserve", Amount: total, USDQuote: quote}, true)
	return err
}

func ReserveUSD(userID int, ref string, total int64, quote USDQuote) error {
	_, err := postUSD(USDEntry{UserID: userID, Reference: ref, Kind: "reserve", Amount: total, USDQuote: quote}, false)
	return err
}

// SettleUSD returns the account right after the charge, or nil if the charge had
// been posted before.
func SettleUSD(userID int, ref string, actual int64, quote USDQuote, listUSD string) (*USDAccount, error) {
	return postUSD(USDEntry{UserID: userID, Reference: ref, Kind: "settle", Amount: actual, USDQuote: quote, ListUSD: listUSD}, false)
}

func RefundUSD(userID int, ref string) error {
	_, err := postUSD(USDEntry{UserID: userID, Reference: ref, Kind: "refund"}, false)
	return err
}

// A fixed lowercase digest avoids collation-dependent reference matching.
func usdJournalKey(scope int, reference string) string {
	return hex.EncodeToString(common.Sha256Raw(fmt.Appendf(nil, "%d:%s", scope, reference)))
}

// postUSD returns the account as the entry left it. Replaying a credit or
// terminal entry succeeds without writing one and returns nil.
func postUSD(entry USDEntry, firstOnly bool) (posted *USDAccount, err error) {
	if entry.UserID <= 0 || !validUSDLabel(entry.Reference, 128) || entry.Amount < 0 {
		return nil, ErrUSDInvalid
	}
	// Credit receipts are unique across users. Request IDs are user-scoped.
	scope := entry.UserID
	if entry.Kind == "credit" {
		if entry.Amount == 0 || entry.Amount > common.MaxWalletQuota {
			return nil, ErrUSDInvalid
		}
		scope = 0
	} else if entry.Amount > common.MaxQuota {
		return nil, ErrUSDInvalid
	}
	entry.JournalKey = usdJournalKey(scope, entry.Reference)
	err = DB.Transaction(func(tx *gorm.DB) error {
		// Lock the draft before the account, so that a credit racing the switch
		// waits for it and then finds the account in use.
		var draft USDDraft
		if entry.Kind == "credit" {
			if err := lockForUpdate(tx).Where("user_id = ?", entry.UserID).Find(&draft).Error; err != nil {
				return err
			}
		}
		var account USDAccount
		result := lockForUpdate(tx).Where("user_id = ?", entry.UserID).Find(&account)
		if result.Error != nil {
			return result.Error
		}
		prepared := result.RowsAffected == 0 && draft.UserID != 0
		if prepared {
			account = draft.USDAccount
		} else if result.RowsAffected == 0 {
			return ErrUSDConflict
		}
		var last USDEntry
		if err := tx.Where("journal_key = ?", entry.JournalKey).Order("revision DESC").Limit(1).Find(&last).Error; err != nil {
			return err
		}
		if last.ID != 0 && (firstOnly || last.UserID != entry.UserID || last.Reference != entry.Reference) {
			return ErrUSDConflict
		}
		if last.ID != 0 && last.Kind != "reserve" {
			// Credits and terminal events can only be replayed verbatim.
			// Refunds have no caller-supplied amount or quote.
			if last.Kind != entry.Kind || (entry.Kind != "refund" && (last.Amount != entry.Amount || last.USDQuote != entry.USDQuote || last.ListUSD != entry.ListUSD)) {
				return ErrUSDConflict
			}
			return nil
		}
		entry.Revision = last.Revision + 1
		switch entry.Kind {
		case "credit":
			entry.Delta = entry.Amount
		case "reserve":
			if !validUSDLabel(entry.Model, 256) || !validUSDLabel(entry.PriceVersion, 128) {
				return ErrUSDInvalid
			}
			if entry.PriceVersion != account.PriceVersion || entry.Version != account.Version || entry.RateBPS <= 0 || entry.RateBPS > 10000 || entry.RateBPS != account.Rates[entry.Group] {
				return ErrUSDConflict
			}
			// Check even zero-value holds. The token in Redis may still be
			// enabled after its database row was disabled, deleted or expired.
			var user User
			auth := lockForUpdate(tx).Select("id", "status").Where("id = ?", entry.UserID).Find(&user)
			if auth.Error != nil {
				return auth.Error
			}
			if auth.RowsAffected != 1 || user.Status != common.UserStatusEnabled {
				return ErrUSDConflict
			}
			if entry.TokenID > 0 {
				var token Token
				r := lockForUpdate(tx).Select("id", "status", "expired_time").Where("id = ? AND user_id = ?", entry.TokenID, entry.UserID).Find(&token)
				if r.Error != nil {
					return r.Error
				}
				if r.RowsAffected != 1 || token.Status != common.TokenStatusEnabled || (token.ExpiredTime != -1 && token.ExpiredTime <= common.GetTimestamp()) {
					return ErrUSDConflict
				}
			}
			// Fallback attempts may change the quote but cannot release money
			// until a single terminal settlement or refund.
			entry.Amount = max(last.Amount, entry.Amount)
			entry.Delta = last.Amount - entry.Amount
			if (last.ID == 0 && account.Balance <= 0) || (entry.Delta < 0 && account.Balance < -entry.Delta) {
				return ErrUSDInsufficient
			}
			if last.ID != 0 && entry.Delta == 0 && entry.USDQuote == last.USDQuote {
				return nil
			}
			account.Held -= entry.Delta
		case "settle", "refund":
			if last.Kind != "reserve" {
				return ErrUSDConflict
			}
			// Rate changes after authorization do not reprice in-flight work.
			if entry.Kind == "refund" {
				entry.USDQuote, entry.Amount = last.USDQuote, last.Amount
				entry.Delta = last.Amount
			} else {
				if entry.USDQuote != last.USDQuote {
					return ErrUSDConflict
				}
				entry.Delta = last.Amount - entry.Amount
			}
			account.Held -= last.Amount
		default:
			return ErrUSDInvalid
		}
		account.Balance += entry.Delta
		// Include outstanding holds in the cap: a credit must never leave
		// insufficient headroom to fully refund any authorized request.
		if account.Held < 0 || account.Held > common.MaxWalletQuota ||
			account.Balance < -common.MaxWalletQuota || account.Balance > common.MaxWalletQuota-account.Held {
			return ErrUSDInvalid
		}
		entry.Balance = account.Balance
		if prepared {
			draft.USDAccount = account
			result = tx.Model(&draft).Select("Balance", "Held").Updates(&draft)
		} else {
			result = tx.Model(&account).Select("Balance", "Held").Updates(&account)
		}
		if result.Error != nil {
			return result.Error
		}
		posted = &account
		return tx.Create(&entry).Error
	})
	if err != nil {
		return nil, err
	}
	return posted, nil
}
