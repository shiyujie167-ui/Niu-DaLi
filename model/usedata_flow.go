package model

import (
	"fmt"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

type FlowQuotaData struct {
	UserID      int    `json:"user_id,omitempty" gorm:"column:user_id"`
	Username    string `json:"username,omitempty" gorm:"column:username"`
	NodeName    string `json:"node_name,omitempty" gorm:"column:node_name"`
	TokenID     int    `json:"token_id,omitempty" gorm:"column:token_id"`
	TokenName   string `json:"token_name,omitempty" gorm:"-"`
	UseGroup    string `json:"use_group" gorm:"column:use_group"`
	ChannelID   int    `json:"channel_id,omitempty" gorm:"column:channel_id"`
	ChannelName string `json:"channel_name,omitempty" gorm:"-"`
	ModelName   string `json:"model_name" gorm:"column:model_name"`
	TokenUsed   int    `json:"token_used" gorm:"column:token_used"`
	Count       int    `json:"count" gorm:"column:count"`
	Quota       int    `json:"quota" gorm:"column:quota"`
	USDUnits    int64  `json:"usd_units,omitempty" gorm:"column:usd_units"`
}

func GetFlowQuotaData(startTime int64, endTime int64, username string, userID int, role int) ([]*FlowQuotaData, error) {
	switch {
	case role >= common.RoleRootUser:
		return getRootFlowQuotaData(startTime, endTime, username)
	case role >= common.RoleAdminUser:
		return getAdminFlowQuotaData(startTime, endTime, username)
	case role >= common.RoleViewerUser:
		return getViewerFlowQuotaData(startTime, endTime, username)
	default:
		return getSelfFlowQuotaData(startTime, endTime, userID)
	}
}

// sumFlowQuotaData adds up the flow data that meets the conditions, with one row
// for each combination of the columns.
func sumFlowQuotaData(columns string, startTime int64, endTime int64, conditions map[string]any) ([]*FlowQuotaData, error) {
	rows, charges := make([]*FlowQuotaData, 0), make([]*FlowQuotaData, 0)
	matching := func(query *gorm.DB) *gorm.DB {
		return query.Where("use_group <> ''").
			Where("created_at >= ? and created_at <= ?", startTime, endTime).
			Where(conditions)
	}
	err := matching(DB.Table("quota_data")).
		Select(columns + ", sum(count) as count, sum(quota) as quota, sum(token_used) as token_used").
		Group(columns).
		Order("quota DESC").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	// The logs behind USD usage do not name the node.
	columns = strings.Replace(columns, "node_name, ", "", 1)
	err = matching(DB.Model(&USDUsage{})).
		Select(columns + ", sum(usd_units) as usd_units").
		Group(columns).
		Order("usd_units DESC").
		Find(&charges).Error
	if err != nil {
		return nil, err
	}
	return addFlowUSD(rows, charges), nil
}

// addFlowUSD adds the charges to the rows they belong to. Where several nodes
// served the same usage, they share the charge by their number of requests.
func addFlowUSD(rows []*FlowQuotaData, charges []*FlowQuotaData) []*FlowQuotaData {
	type rowKey struct {
		userID, tokenID, channelID    int
		username, useGroup, modelName string
	}
	keyOf := func(row *FlowQuotaData) rowKey {
		return rowKey{row.UserID, row.TokenID, row.ChannelID, row.Username, row.UseGroup, row.ModelName}
	}
	byKey := make(map[rowKey][]*FlowQuotaData, len(rows))
	for _, row := range rows {
		byKey[keyOf(row)] = append(byKey[keyOf(row)], row)
	}
	for _, charge := range charges {
		nodes := byKey[keyOf(charge)]
		if len(nodes) == 0 {
			rows = append(rows, charge)
			continue
		}
		requests := 0
		for _, node := range nodes {
			requests += node.Count
		}
		// Whatever rounding leaves over goes to the first node.
		rest := charge.USDUnits
		for _, node := range nodes[1:] {
			node.USDUnits = int64(float64(charge.USDUnits) * float64(node.Count) / float64(max(requests, 1)))
			rest -= node.USDUnits
		}
		nodes[0].USDUnits = rest
	}
	return rows
}

func getSelfFlowQuotaData(startTime int64, endTime int64, userID int) ([]*FlowQuotaData, error) {
	rows, err := sumFlowQuotaData("token_id, use_group, model_name", startTime, endTime, map[string]any{"user_id": userID})
	if err != nil {
		return nil, err
	}
	return rows, fillFlowTokenNames(rows)
}

func flowUserConditions(username string) map[string]any {
	if username == "" {
		return nil
	}
	return map[string]any{"username": username}
}

func getAdminFlowQuotaData(startTime int64, endTime int64, username string) ([]*FlowQuotaData, error) {
	rows, err := sumFlowQuotaData("user_id, username, use_group, model_name, channel_id", startTime, endTime, flowUserConditions(username))
	if err != nil {
		return nil, err
	}
	return rows, fillFlowChannelNames(rows)
}

// getViewerFlowQuotaData is the site-wide flow for read-only viewers. It never
// selects channel_id, so upstream channels are absent from the projection.
func getViewerFlowQuotaData(startTime int64, endTime int64, username string) ([]*FlowQuotaData, error) {
	return sumFlowQuotaData("user_id, username, use_group, model_name", startTime, endTime, flowUserConditions(username))
}

func getRootFlowQuotaData(startTime int64, endTime int64, username string) ([]*FlowQuotaData, error) {
	rows, err := sumFlowQuotaData("user_id, username, node_name, token_id, use_group, model_name, channel_id", startTime, endTime, flowUserConditions(username))
	if err != nil {
		return nil, err
	}
	if err := fillFlowTokenNames(rows); err != nil {
		return rows, err
	}
	return rows, fillFlowChannelNames(rows)
}

func fillFlowTokenNames(rows []*FlowQuotaData) error {
	tokenIDSet := make(map[int]struct{})
	tokenIDs := make([]int, 0)
	for _, row := range rows {
		if row.TokenID == 0 {
			continue
		}
		if _, ok := tokenIDSet[row.TokenID]; ok {
			continue
		}
		tokenIDSet[row.TokenID] = struct{}{}
		tokenIDs = append(tokenIDs, row.TokenID)
	}
	if len(tokenIDs) == 0 {
		return nil
	}

	var tokens []struct {
		Id   int    `gorm:"column:id"`
		Name string `gorm:"column:name"`
	}
	if err := DB.Model(&Token{}).Select("id, name").Where("id IN ?", tokenIDs).Find(&tokens).Error; err != nil {
		return err
	}
	tokenNameByID := make(map[int]string, len(tokens))
	for _, token := range tokens {
		tokenNameByID[token.Id] = token.Name
	}
	// Deleted tokens are intentionally not resolved here: leave TokenName empty
	// so the frontend can render a localized "deleted (id)" label instead.
	for _, row := range rows {
		if name := tokenNameByID[row.TokenID]; name != "" {
			row.TokenName = name
		}
	}
	return nil
}

func fillFlowChannelNames(rows []*FlowQuotaData) error {
	channelIDSet := make(map[int]struct{})
	channelIDs := make([]int, 0)
	for _, row := range rows {
		if row.ChannelID == 0 {
			continue
		}
		if _, ok := channelIDSet[row.ChannelID]; ok {
			continue
		}
		channelIDSet[row.ChannelID] = struct{}{}
		channelIDs = append(channelIDs, row.ChannelID)
	}
	if len(channelIDs) == 0 {
		return nil
	}

	channelNameByID := make(map[int]string, len(channelIDs))
	if common.MemoryCacheEnabled {
		for _, channelID := range channelIDs {
			if channel, err := CacheGetChannel(channelID); err == nil {
				channelNameByID[channelID] = channel.Name
			}
		}
	} else {
		var channels []struct {
			Id   int    `gorm:"column:id"`
			Name string `gorm:"column:name"`
		}
		if err := DB.Table("channels").Select("id, name").Where("id IN ?", channelIDs).Find(&channels).Error; err != nil {
			return err
		}
		for _, channel := range channels {
			channelNameByID[channel.Id] = channel.Name
		}
	}
	for _, row := range rows {
		if name := channelNameByID[row.ChannelID]; name != "" {
			row.ChannelName = name
			continue
		}
		if row.ChannelID > 0 {
			row.ChannelName = fmt.Sprintf("channel-%d", row.ChannelID)
		}
	}
	return nil
}
