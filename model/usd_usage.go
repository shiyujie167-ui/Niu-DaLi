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
