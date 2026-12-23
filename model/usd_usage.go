package model

import (
	"errors"
	"maps"
	"slices"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// USDUsage adds up per hour what USD customers were charged, split the way
// quota_data splits the quota. It is kept apart because the logs it is
// collected from do not name the node that served a request.
type USDUsage struct {
	ID        int    `gorm:"primaryKey"`
	UserID    int    `gorm:"not null"`
	Username  string `gorm:"not null"`
	ModelName string `gorm:"not null"`
	CreatedAt int64  `gorm:"not null;index"`
	UseGroup  string `gorm:"not null"`
	TokenID   int    `gorm:"not null"`
	ChannelID int    `gorm:"not null"`
	USDUnits  int64  `gorm:"not null"`
}

// USDUsageCursor is the single row that says up to when the logs are collected.
type USDUsageCursor struct {
	ID             int   `gorm:"primaryKey;autoIncrement:false"`
	CollectedUntil int64 `gorm:"not null"`
}

// A log is written moments after its timestamp is taken. The delay leaves out
// the ones that may still be on their way.
const usdUsageDelaySeconds = 120

var errUSDUsageCollected = errors.New("another node collected this USD usage")

// CollectUSDUsage adds the charges logged since the last run to USDUsage and to
// the channels that served them. The first run starts at the first USD charge.
// Reading the logs instead of counting along with each request covers what an
// older release serves during an upgrade or after a rollback, and the cursor
// moves in the same transaction, so no charge is missed or counted twice.
func CollectUSDUsage() error {
	return collectUSDUsage(common.GetTimestamp() - usdUsageDelaySeconds)
}

func collectUSDUsage(until int64) error {
	// Read after until is set: nobody enrolled later has older charges.
	usdUsers, err := usdUserIDs()
	if err != nil || len(usdUsers) == 0 {
		return err
	}
	var cursor USDUsageCursor
	if err := DB.Limit(1).Find(&cursor).Error; err != nil {
		return err
	}
	if cursor.ID == 0 {
		cursor.ID = 1
		if err := DB.Model(&USDEntry{}).Select("COALESCE(MIN(created_at), 0)").Scan(&cursor.CollectedUntil).Error; err != nil {
			return err
		}
		if cursor.CollectedUntil == 0 {
			return nil
		}
		created := DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&cursor)
		if created.Error != nil || created.RowsAffected == 0 {
			return created.Error
		}
	}
	for cursor.CollectedUntil < until {
		hour := cursor.CollectedUntil - cursor.CollectedUntil%3600
		end := min(hour+3600, until)
		usage, err := loggedUSDUsage(usdUsers, cursor.CollectedUntil, end)
		if err != nil {
			return err
		}
		err = DB.Transaction(func(tx *gorm.DB) error {
			moved := tx.Model(&USDUsageCursor{}).Where("id = ? AND collected_until = ?", cursor.ID, cursor.CollectedUntil).Update("collected_until", end)
			if moved.Error != nil {
				return moved.Error
			}
			if moved.RowsAffected == 0 {
				return errUSDUsageCollected
			}
			return addUSDUsage(tx, hour, usage)
		})
		if errors.Is(err, errUSDUsageCollected) {
			return nil
		}
		if err != nil {
			return err
		}
		cursor.CollectedUntil = end
	}
	return nil
}

// loggedUSDUsage adds up the charges logged in [start, end).
func loggedUSDUsage(usdUsers []int, start, end int64) (usage []USDUsage, err error) {
	logs, units := loggedUSD(LOG_DB.Table("logs").Where("created_at >= ? AND created_at < ?", start, end), usdUsers)
	columns := "user_id, username, model_name, " + logGroupCol + ", token_id, channel_id"
	err = logs.Select("user_id, username, model_name, " + logGroupCol + " AS use_group, token_id, channel_id, " + units + " AS usd_units").
		Group(columns).Scan(&usage).Error
	return usage, err
}

func addUSDUsage(tx *gorm.DB, hour int64, usage []USDUsage) error {
	channels := make(map[int]int64)
	for _, item := range usage {
		if item.USDUnits == 0 {
			continue
		}
		item.CreatedAt = hour
		channels[item.ChannelID] += item.USDUnits
		added := tx.Model(&USDUsage{}).
			Where("created_at = ? AND user_id = ? AND username = ? AND model_name = ? AND use_group = ? AND token_id = ? AND channel_id = ?",
				hour, item.UserID, item.Username, item.ModelName, item.UseGroup, item.TokenID, item.ChannelID).
			Update("usd_units", gorm.Expr("usd_units + ?", item.USDUnits))
		if added.Error != nil {
			return added.Error
		}
		if added.RowsAffected == 0 {
			if err := tx.Create(&item).Error; err != nil {
				return err
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(channels)) {
		// The model does not let anything else update this column.
		err := tx.Table("channels").Where("id = ?", id).Update("used_usd_units", gorm.Expr("used_usd_units + ?", channels[id])).Error
		if err != nil {
			return err
		}
	}
	return nil
}

// USDUsageByToken returns what the given keys of a customer were charged; a key
// without charges is missing. USDTokenSpent reads every charge for this, and a
// busy customer makes 100,000 a day. Here the collected usage covers all but the
// last minutes, and only the entries since then are added up.
func USDUsageByToken(userID int, tokenIDs []int) (map[int]int64, error) {
	spent := make(map[int]int64)
	if len(tokenIDs) == 0 {
		return spent, nil
	}
	type tokenUnits struct {
		CollectedUntil int64
		TokenID        int
		Units          int64
	}
	// One statement reads the cursor and the usage it stands for.
	var collected []tokenUnits
	err := DB.Table("usd_usage_cursors").
		Select("collected_until, COALESCE(token_id, 0) AS token_id, COALESCE(SUM(usd_units), 0) AS units").
		Joins("LEFT JOIN usd_usages ON user_id = ? AND token_id IN ?", userID, tokenIDs).
		Group("collected_until, usd_usages.token_id").Scan(&collected).Error
	if err != nil {
		return nil, err
	}
	var collectedUntil int64
	for _, row := range collected {
		collectedUntil = row.CollectedUntil
		if row.TokenID > 0 {
			spent[row.TokenID] = row.Units
		}
	}
	var recent []tokenUnits
	err = DB.Model(&USDEntry{}).Select("token_id, SUM(amount) AS units").
		Where("user_id = ? AND kind = ? AND token_id IN ? AND created_at >= ?", userID, "settle", tokenIDs, collectedUntil).
		Group("token_id").Scan(&recent).Error
	if err != nil {
		return nil, err
	}
	for _, row := range recent {
		spent[row.TokenID] += row.Units
	}
	return spent, nil
}
