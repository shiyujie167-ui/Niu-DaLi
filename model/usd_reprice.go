package model

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/shopspring/decimal"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"gorm.io/gorm"
)

const (
	USDRepriceApplying  = "applying"
	USDRepriceApplied   = "applied"
	USDRepriceRestoring = "restoring"
	USDRepriceRestored  = "restored"

	maxUSDRepriceEntries = 1_000_000
	usdRepriceBatch      = 500
	// A charge can be posted again for a while and is logged a moment later.
	// Leave out what may still be moving.
	usdRepriceMargin = 600
)

var (
	ErrUSDRepriceChanged     = errors.New("the charges to reprice changed")
	ErrUSDRepriceUnavailable = errors.New("logged charges cannot be rewritten in this log database")
	errUSDUsagePending       = errors.New("the USD usage of these charges is not collected yet")
)

// USDReprice recalculates past charges of a customer at the rates now in use.
// The difference moves in one ledger entry right away. After that the charges,
// their logs and the usage added up from those are rewritten in batches, so
// that the customer's requests never wait for it.
type USDReprice struct {
	ID         int    `json:"id" gorm:"primaryKey"`
	UserID     int    `json:"-" gorm:"not null;index"`
	OperatorID int    `json:"operator_id" gorm:"not null"`
	Since      int64  `json:"since" gorm:"not null"`
	Until      int64  `json:"until" gorm:"not null"`
	Entries    int    `json:"entries" gorm:"not null"`
	Charged    int64  `json:"-" gorm:"not null"`
	Corrected  int64  `json:"-" gorm:"not null"`
	Status     string `json:"status" gorm:"size:16;not null;index"`
	Rewritten  int    `json:"rewritten" gorm:"not null"`
	LastItemID int    `json:"-" gorm:"not null"`
	CreatedAt  int64  `json:"created_at" gorm:"autoCreateTime"`
}

// USDRepriceItem keeps what one charge was before, so that it can be restored.
type USDRepriceItem struct {
	ID        int   `gorm:"primaryKey;index:,composite:batch,priority:2"`
	RepriceID int   `gorm:"not null;index:,composite:batch,priority:1"`
	EntryID   int   `gorm:"not null"`
	TokenID   int   `gorm:"not null"`
	OldRate   int   `gorm:"not null"`
	NewRate   int   `gorm:"not null"`
	OldAmount int64 `gorm:"not null"`
	NewAmount int64 `gorm:"not null"`
}

// USDRepriceGroup sums up the charges of a group that were made at one rate.
type USDRepriceGroup struct {
	Group     string
	OldRate   int
	NewRate   int
	Entries   int
	Charged   int64
	Corrected int64
}

// USDRepricePlan is what a reprice would do. Skipped counts paid charges that
// do not follow from their list price and therefore stay as they are.
type USDRepricePlan struct {
	Version   int
	Until     int64
	Entries   int
	Skipped   int
	Charged   int64
	Corrected int64
	Groups    []USDRepriceGroup
	items     []USDRepriceItem
}

// usdCharge is what a list price costs at a rate, rounded like a settlement.
func usdCharge(listUSD string, rateBPS int) (units int64, ok bool) {
	price, err := decimal.NewFromString(listUSD)
	if err != nil || price.IsNegative() {
		return 0, false
	}
	rate := decimal.New(int64(rateBPS), -4)
	charge, clamp := common.QuotaFromDecimalChecked(price.Mul(rate).Mul(decimal.NewFromInt(relaycommon.USDQuotaPerUnit)))
	return int64(charge), clamp == nil
}

// PlanUSDReprice compares the charges made in [since, until) with what they
// cost at the current rates. Without until it covers everything up to now.
func PlanUSDReprice(userID int, since, until int64) (*USDRepricePlan, error) {
	if userID <= 0 || since < 0 || until < 0 || (until != 0 && until <= since) {
		return nil, ErrUSDInvalid
	}
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return nil, ErrUSDRepriceUnavailable
	}
	account, err := GetUSDAccount(userID)
	if err != nil {
		return nil, err
	}
	if account == nil {
		return nil, ErrUSDConflict
	}
	var cursor USDUsageCursor
	if err := DB.Limit(1).Find(&cursor).Error; err != nil {
		return nil, err
	}
	settled := max(cursor.CollectedUntil-usdRepriceMargin, 0)
	if until == 0 || until > settled {
		until = settled
	}
	plan := &USDRepricePlan{Version: account.Version, Until: until}
	if len(account.Rates) == 0 {
		return plan, nil
	}
	outdated := DB.Where("1 = 0")
	for _, group := range slices.Sorted(maps.Keys(account.Rates)) {
		outdated = outdated.Or("billing_group = ? AND rate_bps <> ?", group, account.Rates[group])
	}
	type change struct {
		group string
		from  int
	}
	groups := make(map[change]*USDRepriceGroup)
	for lastID := 0; ; {
		var entries []USDEntry
		err := DB.Select("id", "amount", "list_usd", "token_id", "billing_group", "rate_bps").
			Where("user_id = ? AND kind = ? AND id > ? AND created_at >= ? AND created_at < ?", userID, "settle", lastID, since, until).
			Where(outdated).Order("id").Limit(10_000).Find(&entries).Error
		if err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			break
		}
		lastID = entries[len(entries)-1].ID
		for _, entry := range entries {
			// A database may match group names regardless of case.
			rate, ok := account.Rates[entry.Group]
			if !ok || rate == entry.RateBPS || entry.RateBPS <= 0 {
				continue
			}
			item := USDRepriceItem{EntryID: entry.ID, TokenID: entry.TokenID, OldRate: entry.RateBPS, NewRate: rate, OldAmount: entry.Amount}
			// What was free stays free. A paid charge must follow from its list
			// price; floating point may have rounded it to the next unit.
			if entry.Amount != 0 {
				before, ok := usdCharge(entry.ListUSD, entry.RateBPS)
				after, fits := usdCharge(entry.ListUSD, rate)
				if !ok || !fits || before-entry.Amount > 1 || entry.Amount-before > 1 {
					plan.Skipped++
					continue
				}
				item.NewAmount = after
			}
			if len(plan.items) == maxUSDRepriceEntries {
				return nil, ErrUSDInvalid
			}
			plan.items = append(plan.items, item)
			group := groups[change{entry.Group, entry.RateBPS}]
			if group == nil {
				group = &USDRepriceGroup{Group: entry.Group, OldRate: entry.RateBPS, NewRate: rate}
				groups[change{entry.Group, entry.RateBPS}] = group
			}
			group.Entries++
			group.Charged += item.OldAmount
			group.Corrected += item.NewAmount
			plan.Charged += item.OldAmount
			plan.Corrected += item.NewAmount
		}
	}
	plan.Entries = len(plan.items)
	for _, group := range groups {
		plan.Groups = append(plan.Groups, *group)
	}
	slices.SortFunc(plan.Groups, func(a, b USDRepriceGroup) int {
		if order := strings.Compare(a.Group, b.Group); order != 0 {
			return order
		}
		return a.OldRate - b.OldRate
	})
	return plan, nil
}

// StartUSDReprice charges the difference the operator confirmed, or returns it
// if the charges get lower. It starts nothing if the plan is no longer the same.
func StartUSDReprice(userID, operatorID int, since, until int64, version, entries int, difference int64) (*USDReprice, error) {
	if until <= 0 || entries <= 0 {
		return nil, ErrUSDInvalid
	}
	latest, err := latestUSDRepriceID(DB, userID)
	if err != nil {
		return nil, err
	}
	plan, err := PlanUSDReprice(userID, since, until)
	if err != nil {
		return nil, err
	}
	if plan.Until != until || plan.Version != version || plan.Entries != entries || plan.Corrected-plan.Charged != difference {
		return nil, ErrUSDRepriceChanged
	}
	job := &USDReprice{UserID: userID, OperatorID: operatorID, Since: since, Until: until, Entries: entries,
		Charged: plan.Charged, Corrected: plan.Corrected, Status: USDRepriceApplying}
	var tokens []usdTokenCharge
	err = DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(job).Error; err != nil {
			return err
		}
		for i := range plan.items {
			plan.items[i].RepriceID = job.ID
		}
		if err := tx.CreateInBatches(plan.items, 1000).Error; err != nil {
			return err
		}
		// Lock the account last: requests of the customer wait for it.
		var account USDAccount
		if err := lockForUpdate(tx).Where("user_id = ?", userID).Find(&account).Error; err != nil {
			return err
		}
		var others int64
		err := tx.Model(&USDReprice{}).Where("user_id = ? AND id <> ? AND (id > ? OR status IN ?)", userID, job.ID, latest,
			[]string{USDRepriceApplying, USDRepriceRestoring}).Count(&others).Error
		if err != nil {
			return err
		}
		if others != 0 || account.Version != version {
			return ErrUSDRepriceChanged
		}
		tokens, err = job.post(tx, &account, false)
		return err
	})
	if err != nil {
		return nil, err
	}
	applyTokenCharges(tokens)
	return job, nil
}

// RestoreUSDReprice undoes the customer's latest reprice.
func RestoreUSDReprice(userID, id int) error {
	if userID <= 0 || id <= 0 {
		return ErrUSDInvalid
	}
	var tokens []usdTokenCharge
	err := DB.Transaction(func(tx *gorm.DB) error {
		var account USDAccount
		if err := lockForUpdate(tx).Where("user_id = ?", userID).Find(&account).Error; err != nil {
			return err
		}
		var job USDReprice
		if err := tx.Where("user_id = ? AND status <> ?", userID, USDRepriceRestored).Order("id DESC").Limit(1).Find(&job).Error; err != nil {
			return err
		}
		if job.ID != id || job.Status != USDRepriceApplied {
			return ErrUSDRepriceChanged
		}
		restoring := tx.Model(&USDReprice{}).Where("id = ? AND status = ?", id, USDRepriceApplied).
			Updates(map[string]any{"status": USDRepriceRestoring, "rewritten": 0, "last_item_id": 0})
		if restoring.Error != nil {
			return restoring.Error
		}
		if restoring.RowsAffected != 1 {
			return ErrUSDRepriceChanged
		}
		var err error
		tokens, err = job.post(tx, &account, true)
		return err
	})
	if err == nil {
		applyTokenCharges(tokens)
	}
	return err
}

func latestUSDRepriceID(tx *gorm.DB, userID int) (id int, err error) {
	err = tx.Model(&USDReprice{}).Select("COALESCE(MAX(id), 0)").Where("user_id = ?", userID).Scan(&id).Error
	return id, err
}

type usdTokenCharge struct {
	TokenID int
	Key     string
	Units   int64
}

// post moves the difference between the wallet and the charges. The balances
// of earlier entries stay what they were at the time; this entry closes the gap.
func (r *USDReprice) post(tx *gorm.DB, account *USDAccount, restore bool) ([]usdTokenCharge, error) {
	charge, reference := r.Corrected-r.Charged, fmt.Sprintf("reprice-%d", r.ID)
	if restore {
		charge, reference = -charge, reference+"-restore"
	}
	if account.UserID != r.UserID {
		return nil, ErrUSDConflict
	}
	if charge > 0 && account.Balance < charge {
		return nil, ErrUSDInsufficient
	}
	if account.Balance-charge > common.MaxWalletQuota-account.Held {
		return nil, ErrUSDInvalid
	}
	if charge != 0 {
		account.Balance -= charge
		if err := tx.Model(account).Select("Balance").Updates(account).Error; err != nil {
			return nil, err
		}
		entry := USDEntry{UserID: r.UserID, Kind: "reprice", Reference: reference, Amount: max(charge, -charge), Delta: -charge,
			Balance: account.Balance, JournalKey: usdJournalKey(r.UserID, reference), Revision: 1}
		if err := tx.Create(&entry).Error; err != nil {
			return nil, err
		}
	}
	var tokens []usdTokenCharge
	err := tx.Model(&USDRepriceItem{}).Select("token_id, SUM(new_amount - old_amount) AS units").
		Where("reprice_id = ? AND token_id > 0", r.ID).Group("token_id").Order("token_id").Scan(&tokens).Error
	if err != nil {
		return nil, err
	}
	for i := range tokens {
		if restore {
			tokens[i].Units = -tokens[i].Units
		}
		var token Token
		if err := lockForUpdate(tx).Select([]string{"Id", "Key"}).Where("id = ? AND user_id = ?", tokens[i].TokenID, r.UserID).Find(&token).Error; err != nil {
			return nil, err
		}
		if token.Id == 0 || tokens[i].Units == 0 {
			continue // A deleted key has no budget to correct.
		}
		tokens[i].Key = token.Key
		err := tx.Model(&Token{}).Where("id = ?", token.Id).Updates(map[string]any{
			"remain_quota": gorm.Expr("remain_quota - ?", tokens[i].Units),
			"used_quota":   gorm.Expr("used_quota + ?", tokens[i].Units),
		}).Error
		if err != nil {
			return nil, err
		}
	}
	return tokens, nil
}

// applyTokenCharges brings the cached counters in line with the committed ones.
func applyTokenCharges(tokens []usdTokenCharge) {
	if !common.RedisEnabled {
		return
	}
	for _, token := range tokens {
		if token.Key == "" {
			continue
		}
		if _, err := cacheApplyTokenQuotaDelta(token.TokenID, token.Key, -token.Units); err != nil {
			common.SysLog(common.LogText("failed to decrease token quota: %s", err.Error()))
		}
	}
}

// ListUSDReprices returns the newest reprices of a customer first.
func ListUSDReprices(userID, limit int) (jobs []USDReprice, err error) {
	err = DB.Where("user_id = ?", userID).Order("id DESC").Limit(limit).Find(&jobs).Error
	return jobs, err
}

// UnfinishedUSDReprices returns the reprices that still have charges to rewrite.
func UnfinishedUSDReprices() (ids []int, err error) {
	err = DB.Model(&USDReprice{}).Where("status IN ?", []string{USDRepriceApplying, USDRepriceRestoring}).Order("id").Pluck("id", &ids).Error
	return ids, err
}

// ContinueUSDReprice rewrites the next batch of charges and reports whether
// none is left. The progress moves in the same transaction, so several nodes
// may work on the same reprice and an interrupted one continues where it was.
func ContinueUSDReprice(id int) (finished bool, err error) {
	var job USDReprice
	if err := DB.Where("id = ?", id).Find(&job).Error; err != nil {
		return false, err
	}
	next, restore := USDRepriceApplied, false
	switch job.Status {
	case USDRepriceApplying:
	case USDRepriceRestoring:
		next, restore = USDRepriceRestored, true
	default:
		return true, nil
	}
	var items []USDRepriceItem
	if err := DB.Where("reprice_id = ? AND id > ?", id, job.LastItemID).Order("id").Limit(usdRepriceBatch).Find(&items).Error; err != nil {
		return false, err
	}
	progress := DB.Model(&USDReprice{}).Where("id = ? AND status = ? AND last_item_id = ?", id, job.Status, job.LastItemID)
	if len(items) == 0 {
		return true, progress.Update("status", next).Error
	}
	entryIDs := make([]int, len(items))
	for i := range items {
		entryIDs[i] = items[i].EntryID
		if restore {
			items[i].OldRate, items[i].NewRate = items[i].NewRate, items[i].OldRate
			items[i].OldAmount, items[i].NewAmount = items[i].NewAmount, items[i].OldAmount
		}
	}
	var entries []USDEntry
	if err := DB.Select("id", "reference").Where("id IN ?", entryIDs).Find(&entries).Error; err != nil {
		return false, err
	}
	references := make(map[int]string, len(entries))
	for _, entry := range entries {
		references[entry.ID] = entry.Reference
	}
	charges := make(map[string]USDRepriceItem, len(items))
	for _, item := range items {
		charges[references[item.EntryID]] = item
	}
	err = DB.Transaction(func(tx *gorm.DB) error {
		moved := tx.Model(&USDReprice{}).Where("id = ? AND status = ? AND last_item_id = ?", id, job.Status, job.LastItemID).
			Updates(map[string]any{"last_item_id": items[len(items)-1].ID, "rewritten": gorm.Expr("rewritten + ?", len(items))})
		if moved.Error != nil || moved.RowsAffected == 0 {
			return moved.Error // Another node was faster.
		}
		for _, item := range items {
			changed := tx.Model(&USDEntry{}).Where("id = ? AND amount = ? AND rate_bps = ?", item.EntryID, item.OldAmount, item.OldRate).
				Updates(map[string]any{"amount": item.NewAmount, "rate_bps": item.NewRate})
			if changed.Error != nil {
				return changed.Error
			}
			if changed.RowsAffected != 1 {
				return ErrUSDConflict
			}
		}
		return repriceLoggedCharges(tx, job.UserID, charges)
	})
	return false, err
}

// repriceLoggedCharges rewrites the logs of the charges and corrects the usage
// that was added up from them.
func repriceLoggedCharges(tx *gorm.DB, userID int, charges map[string]USDRepriceItem) error {
	// Holding the cursor keeps the collection of usage out.
	var cursor USDUsageCursor
	if err := lockForUpdate(tx).Limit(1).Find(&cursor).Error; err != nil {
		return err
	}
	// A separate log database cannot share the transaction. Its logs are set to
	// what they must be, so writing them again after a failure is harmless.
	logDB := LOG_DB
	if LOG_DB == DB {
		logDB = tx
	}
	var logs []Log
	err := logDB.Where("request_id IN ? AND user_id = ? AND type = ? AND quota = 0", slices.Collect(maps.Keys(charges)), userID, LogTypeConsume).
		Order("id").Find(&logs).Error
	if err != nil {
		return err
	}
	usage := make(map[USDUsage]int64)
	for _, log := range logs {
		charge, ok := charges[log.RequestId]
		units := gjson.Get(log.Other, "usd_calculated_units")
		if !ok || !units.Exists() || (units.Int() != charge.OldAmount && units.Int() != charge.NewAmount) {
			continue
		}
		delete(charges, log.RequestId)
		if log.CreatedAt >= cursor.CollectedUntil {
			return errUSDUsagePending
		}
		if err := repriceLog(&log, charge); err != nil {
			return err
		}
		if err := logDB.Model(&Log{}).Where("id = ?", log.Id).Updates(map[string]any{"other": log.Other, "content": log.Content}).Error; err != nil {
			return err
		}
		usage[USDUsage{UserID: log.UserId, Username: log.Username, ModelName: log.ModelName, CreatedAt: log.CreatedAt - log.CreatedAt%3600,
			UseGroup: log.Group, TokenID: log.TokenId, ChannelID: log.ChannelId}] += charge.NewAmount - charge.OldAmount
	}
	hours := make(map[int64][]USDUsage)
	for row, units := range usage {
		row.USDUnits = units
		hours[row.CreatedAt] = append(hours[row.CreatedAt], row)
	}
	for _, hour := range slices.Sorted(maps.Keys(hours)) {
		if err := addUSDUsage(tx, hour, hours[hour]); err != nil {
			return err
		}
	}
	return nil
}

// repriceLog puts the new rate and charge in the fields that show them.
func repriceLog(log *Log, charge USDRepriceItem) (err error) {
	ratio := decimal.New(int64(charge.NewRate), -4).InexactFloat64()
	fields := []struct {
		name  string
		value any
	}{{"usd_calculated_units", charge.NewAmount}, {"usd_rate_bps", charge.NewRate}, {"group_ratio", ratio}, {"user_group_ratio", ratio}}
	for _, field := range fields {
		if !gjson.Get(log.Other, field.name).Exists() {
			continue
		}
		if log.Other, err = sjson.Set(log.Other, field.name, field.value); err != nil {
			return err
		}
	}
	// The text about tool calls names the part of the charge they account for.
	for i, part := range gjson.Get(log.Other, logOtherContentPartsKey).Array() {
		cost := part.Get("params.quota").String()
		digits := strings.IndexAny(cost, "0123456789")
		if digits < 0 {
			continue
		}
		value, err := decimal.NewFromString(cost[digits:])
		if err != nil {
			continue
		}
		next := cost[:digits] + value.Mul(decimal.NewFromInt(int64(charge.NewRate))).Div(decimal.NewFromInt(int64(charge.OldRate))).StringFixed(6)
		if log.Other, err = sjson.Set(log.Other, fmt.Sprintf("%s.%d.params.quota", logOtherContentPartsKey, i), next); err != nil {
			return err
		}
		log.Content = strings.Replace(log.Content, cost, next, 1)
	}
	return nil
}
