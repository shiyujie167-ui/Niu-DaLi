package model

import (
	"strings"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
)

// 上游余额监控：记录上游站点凭据、按周期采样其账户余额，并结合本站渠道
// 用量估算每个上游的毛利。仅管理员可见。
const (
	BalanceMonitorKindSub2API = "sub2api"
	BalanceMonitorKindNewAPI  = "newapi"
	BalanceMonitorKindOneAPI  = "oneapi"
	BalanceMonitorKindGeneric = "generic"

	// BalanceMonitorSampleIntervalSeconds 是默认采样间隔，同时也是判断
	// "采样是否仍然新鲜" 的基准。
	BalanceMonitorSampleIntervalSeconds = 300
	// BalanceMonitorMaxGapSeconds 超过这个间隔的两个采样点之间不计算消耗，
	// 避免服务长时间停摆后把一次大额变动误记到某个窗口里。
	BalanceMonitorMaxGapSeconds = 3 * 60 * 60
)

// BalanceMonitorSite 是一条上游余额监控配置。AccessToken / Cookie 只用于
// 服务端采样，不会通过 API 返回给前端。
type BalanceMonitorSite struct {
	Id      int    `json:"id"`
	Name    string `json:"name" gorm:"size:64;not null;index"`
	BaseUrl string `json:"base_url" gorm:"size:255;not null"`
	Kind    string `json:"kind" gorm:"size:16;not null"`
	// Unit 表示上游余额的计价单位：cny（直接就是人民币）或 usd（按 CnyPerUsd 换算）。
	// new-api 系上游始终按 quota / quota_per_unit × CnyPerUsd 计算，此字段只影响
	// sub2api / generic 这类直接返回金额的适配器。
	Unit string `json:"unit" gorm:"size:8;not null"`
	// CnyPerUsd 是在这个上游充 1 美元余额实际要付的人民币，0 表示按站内汇率算。
	CnyPerUsd   float64 `json:"cny_per_usd"`
	AccessToken string  `json:"-" gorm:"type:text"`
	Cookie      string  `json:"-" gorm:"type:text"`
	// UserId 是 new-api 系上游的 New-Api-User 头，缺失时部分分支会拒绝请求。
	UserId int `json:"user_id" gorm:"bigint"`
	// ChannelIds 保存本站绑定给该上游的渠道 ID（JSON 数组），用于按渠道
	// 汇总收入。以 JSON 保存以便三种数据库行为一致。
	ChannelIds JSONValue `json:"-" gorm:"type:json"`
	Enabled    bool      `json:"enabled"`
	Remark     string    `json:"remark,omitempty" gorm:"type:varchar(255)"`
	// AlertThreshold 是余额报警阈值（人民币），0 表示不报警。
	AlertThreshold float64 `json:"alert_threshold"`
	// AlertRepeatMinutes 是余额一直低于阈值时再次提醒的间隔（分钟），0 表示只提醒一次。
	AlertRepeatMinutes int `json:"alert_repeat_minutes"`
	// AlertedAt 是余额低于阈值时最近一次发出报警的时间，0 表示当前没有报警。
	AlertedAt   int64          `json:"alerted_at" gorm:"bigint"`
	CreatedTime int64          `json:"created_time" gorm:"bigint"`
	UpdatedTime int64          `json:"updated_time" gorm:"bigint"`
	DeletedAt   gorm.DeletedAt `json:"-" gorm:"index"`
}

// BalanceMonitorSnapshot 是一次采样结果。失败采样也会记录（Ok=false），
// 便于前端展示上游不可用/凭据失效。
type BalanceMonitorSnapshot struct {
	Id        int64   `json:"id" gorm:"primaryKey"`
	SiteId    int     `json:"site_id" gorm:"index:idx_balance_monitor_snapshot_site_ts,priority:1"`
	Ts        int64   `json:"ts" gorm:"bigint;index:idx_balance_monitor_snapshot_site_ts,priority:2"`
	Ok        bool    `json:"ok"`
	Balance   float64 `json:"balance"`
	Currency  string  `json:"currency" gorm:"size:8"`
	LatencyMs int     `json:"latency_ms"`
	Error     string  `json:"error,omitempty" gorm:"type:text"`
}

// BalanceMonitorSpend 是窗口内按相邻采样点余额变化估算出的消耗。
// TopUp 记录余额上升的合计（充值、赠额），不计入成本。充值那一段同时发生的消耗
// 已从上升额里抵掉，余额上看不出来，因此 Spend 和 TopUp 都少了这部分。
type BalanceMonitorSpend struct {
	Spend   float64 `json:"spend"`
	TopUp   float64 `json:"topup"`
	Samples int     `json:"samples"`
	FirstTs int64   `json:"first_ts"`
	LastTs  int64   `json:"last_ts"`
	// Covered 是真正参与计算的相邻区间总秒数（间隔过大的区间被跳过）。
	Covered int64 `json:"covered"`
	// Ranges 是参与计算的时间段（已合并相邻区间，左闭右开）。收入只统计
	// 这些时间段内的日志，保证收入与成本覆盖同一段时间。
	Ranges []BalanceMonitorRange `json:"-"`
	// TopUpRanges 是 Ranges 中余额上升的那些区间，调用方据此补算被充值抵掉的消耗。
	TopUpRanges []BalanceMonitorRange `json:"-"`
}

// BalanceMonitorRange 是一个左闭右开的时间段 [Start, End)。
type BalanceMonitorRange struct {
	Start int64
	End   int64
}

// HasEnabledBalanceMonitorSites 判断是否需要运行采样任务。
func HasEnabledBalanceMonitorSites() bool {
	var count int64
	err := DB.Model(&BalanceMonitorSite{}).Where("enabled = ?", true).Count(&count).Error
	return err == nil && count > 0
}

func GetBalanceMonitorSites() ([]*BalanceMonitorSite, error) {
	var sites []*BalanceMonitorSite
	err := DB.Order("id ASC").Find(&sites).Error
	return sites, err
}

// GetBalanceMonitorSitesWithDeleted 返回全部站点，包括管理员删除过的。自动发现靠删除记录
// 认出管理员不想监控的上游，不再把它加回来。
func GetBalanceMonitorSitesWithDeleted() ([]*BalanceMonitorSite, error) {
	var sites []*BalanceMonitorSite
	err := DB.Unscoped().Order("id ASC").Find(&sites).Error
	return sites, err
}

// GetEnabledChannelsWithBaseURL 返回启用中、填了上游地址的渠道，只取自动发现要用的列，不读 Key。
func GetEnabledChannelsWithBaseURL() ([]*Channel, error) {
	var channels []*Channel
	err := DB.Select("id", "name", "type", "status", "base_url").
		Where("status = ? AND base_url <> ?", common.ChannelStatusEnabled, "").
		Order("id ASC").
		Find(&channels).Error
	return channels, err
}

// GetChannelBaseURLs 返回所有渠道填过的上游地址（去重），包括已停用的渠道：
// 上游余额用完时渠道常被自动停用，这时余额监控仍要能访问它。
func GetChannelBaseURLs() ([]string, error) {
	var baseURLs []string
	err := DB.Model(&Channel{}).Where("base_url <> ?", "").Distinct().Pluck("base_url", &baseURLs).Error
	return baseURLs, err
}

func GetBalanceMonitorSiteById(id int) (*BalanceMonitorSite, error) {
	var site BalanceMonitorSite
	if err := DB.First(&site, id).Error; err != nil {
		return nil, err
	}
	return &site, nil
}

func (s *BalanceMonitorSite) GetChannelIds() []int {
	if len(s.ChannelIds) == 0 {
		return nil
	}
	var ids []int
	if err := common.Unmarshal(s.ChannelIds, &ids); err != nil {
		return nil
	}
	out := make([]int, 0, len(ids))
	seen := make(map[int]struct{}, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func (s *BalanceMonitorSite) SetChannelIds(ids []int) error {
	if ids == nil {
		ids = []int{}
	}
	b, err := common.Marshal(ids)
	if err != nil {
		return err
	}
	s.ChannelIds = JSONValue(b)
	return nil
}

func IsBalanceMonitorSiteNameDuplicated(id int, name string) (bool, error) {
	var count int64
	err := DB.Model(&BalanceMonitorSite{}).Where("name = ? AND id <> ?", name, id).Count(&count).Error
	return count > 0, err
}

func (s *BalanceMonitorSite) Insert() error {
	now := common.GetTimestamp()
	s.CreatedTime = now
	s.UpdatedTime = now
	return DB.Create(s).Error
}

// CNYFactor 返回上游余额折成人民币要乘的倍数，siteRate 是站内汇率。
func (s *BalanceMonitorSite) CNYFactor(siteRate float64) float64 {
	isQuota := s.Kind == BalanceMonitorKindNewAPI || s.Kind == BalanceMonitorKindOneAPI
	if !isQuota && !strings.EqualFold(strings.TrimSpace(s.Unit), "usd") {
		return 1
	}
	if s.CnyPerUsd > 0 {
		return s.CnyPerUsd
	}
	return siteRate
}

// Update 保存站点。折算倍数变了时，已有采样一起换算成新倍数：成本按相邻采样的余额差
// 计算，新旧倍数混在一起会把这次改价算成一大笔消耗或充值。
func (s *BalanceMonitorSite) Update(siteRate float64) error {
	s.UpdatedTime = common.GetTimestamp()
	return DB.Transaction(func(tx *gorm.DB) error {
		// 在锁内读旧设置，两次同时保存不会重复换算。
		var saved BalanceMonitorSite
		if err := lockForUpdate(tx).First(&saved, s.Id).Error; err != nil {
			return err
		}
		// 只看单位和充值价的变化；改上游类型换的是取数方式，旧采样没法按比例换算。
		saved.Kind = s.Kind
		if scale := s.CNYFactor(siteRate) / saved.CNYFactor(siteRate); scale != 1 {
			if err := tx.Model(&BalanceMonitorSnapshot{}).
				Where("site_id = ? AND ok = ?", s.Id, true).
				Update("balance", gorm.Expr("balance * ?", scale)).Error; err != nil {
				return err
			}
		}
		return tx.Save(s).Error
	})
}

// UpdateBalanceMonitorSiteCredentials 只写回凭据列。采样协程持有的站点可能已被
// 管理员修改或删除，整行 Save 会覆盖这些修改甚至重建已删除的站点。
func UpdateBalanceMonitorSiteCredentials(id int, accessToken, cookie string) error {
	return DB.Model(&BalanceMonitorSite{}).Where("id = ?", id).Updates(map[string]any{
		"access_token": accessToken,
		"cookie":       cookie,
		"updated_time": common.GetTimestamp(),
	}).Error
}

// UpdateBalanceMonitorSiteChannelIds 只写回绑定渠道列，原因同上。
func UpdateBalanceMonitorSiteChannelIds(id int, ids []int) error {
	site := &BalanceMonitorSite{}
	if err := site.SetChannelIds(ids); err != nil {
		return err
	}
	return DB.Model(&BalanceMonitorSite{}).Where("id = ?", id).Updates(map[string]any{
		"channel_ids":  site.ChannelIds,
		"updated_time": common.GetTimestamp(),
	}).Error
}

// UpdateBalanceMonitorSiteAlertedAt 只写回报警状态列，原因同上。
func UpdateBalanceMonitorSiteAlertedAt(id int, alertedAt int64) error {
	return DB.Model(&BalanceMonitorSite{}).Where("id = ?", id).Update("alerted_at", alertedAt).Error
}

// UpdateBalanceMonitorSiteAlert 只写报警设置列，并清空报警状态，下次采样按新设置重新判断。
func UpdateBalanceMonitorSiteAlert(id int, threshold float64, repeatMinutes int) error {
	return DB.Model(&BalanceMonitorSite{}).Where("id = ?", id).Updates(map[string]any{
		"alert_threshold":      threshold,
		"alert_repeat_minutes": repeatMinutes,
		"alerted_at":           0,
	}).Error
}

func DeleteBalanceMonitorSiteById(id int) error {
	if err := DB.Delete(&BalanceMonitorSite{}, id).Error; err != nil {
		return err
	}
	return DB.Where("site_id = ?", id).Delete(&BalanceMonitorSnapshot{}).Error
}

func InsertBalanceMonitorSnapshot(s *BalanceMonitorSnapshot) error {
	return DB.Create(s).Error
}

// GetBalanceMonitorLatestSnapshots 返回每个站点最近一次采样（含失败采样）。
func GetBalanceMonitorLatestSnapshots(siteIds []int) (map[int]*BalanceMonitorSnapshot, error) {
	out := make(map[int]*BalanceMonitorSnapshot, len(siteIds))
	for _, id := range siteIds {
		var snap BalanceMonitorSnapshot
		err := DB.Where("site_id = ?", id).Order("ts DESC").First(&snap).Error
		if err != nil {
			if err == gorm.ErrRecordNotFound {
				continue
			}
			return nil, err
		}
		out[id] = &snap
	}
	return out, nil
}

// GetBalanceMonitorSnapshots 返回 [sinceTs, untilTs] 之间、按时间升序的采样点。
func GetBalanceMonitorSnapshots(siteId int, sinceTs, untilTs int64) ([]*BalanceMonitorSnapshot, error) {
	var snaps []*BalanceMonitorSnapshot
	err := DB.Where("site_id = ? AND ts >= ? AND ts <= ?", siteId, sinceTs, untilTs).Order("ts ASC").Find(&snaps).Error
	return snaps, err
}

// GetBalanceMonitorFirstOkTs 返回最早一次带余额的成功采样时间；没有则返回 0。
func GetBalanceMonitorFirstOkTs(siteId int) (int64, error) {
	var first *int64
	err := DB.Model(&BalanceMonitorSnapshot{}).
		Where("site_id = ? AND ok = ?", siteId, true).
		Select("MIN(ts)").
		Scan(&first).Error
	if err != nil || first == nil {
		return 0, err
	}
	return *first, nil
}

// GetBalanceMonitorSpend 按 [sinceTs, untilTs] 之间相邻采样点的余额下降估算上游成本。
func GetBalanceMonitorSpend(siteId int, sinceTs, untilTs int64) (*BalanceMonitorSpend, error) {
	snaps, err := GetBalanceMonitorSnapshots(siteId, sinceTs, untilTs)
	if err != nil {
		return nil, err
	}
	spend := &BalanceMonitorSpend{}
	var prevTs int64
	var prevBal float64
	hasPrev := false
	for _, snap := range snaps {
		if !snap.Ok {
			continue
		}
		spend.Samples++
		if !hasPrev {
			prevTs, prevBal, hasPrev = snap.Ts, snap.Balance, true
			spend.FirstTs = snap.Ts
			continue
		}
		gap := snap.Ts - prevTs
		if gap > 0 && gap <= BalanceMonitorMaxGapSeconds {
			delta := prevBal - snap.Balance
			if delta > 0 {
				spend.Spend += delta
			} else if delta < 0 {
				spend.TopUp -= delta
				spend.TopUpRanges = append(spend.TopUpRanges, BalanceMonitorRange{Start: prevTs, End: snap.Ts})
			}
			spend.Covered += gap
			if last := len(spend.Ranges) - 1; last >= 0 && spend.Ranges[last].End == prevTs {
				spend.Ranges[last].End = snap.Ts
			} else {
				spend.Ranges = append(spend.Ranges, BalanceMonitorRange{Start: prevTs, End: snap.Ts})
			}
		}
		prevTs, prevBal = snap.Ts, snap.Balance
	}
	spend.LastTs = prevTs
	return spend, nil
}

// BalanceMonitorChannelQuota 是按渠道汇总的净消费额度。美元客户的日志 quota 固定为 0，
// 他们的消费单独计在 USDUnits（单位同美元钱包）。
type BalanceMonitorChannelQuota struct {
	ChannelId   int   `json:"channel_id"`
	Quota       int64 `json:"quota"`
	Requests    int64 `json:"requests"`
	USDRequests int64 `json:"usd_requests"`
	USDUnits    int64 `json:"usd_units"`
}

// SumBalanceMonitorChannelQuota 汇总绑定渠道在给定时间段内的净消费额度
// （消费 type=2 减去退款 type=6）与消费请求数。日志可能存放在独立的 LOG_DB（含
// ClickHouse），因此统一走 LOG_DB 而不是主库。
func SumBalanceMonitorChannelQuota(channelIds []int, ranges []BalanceMonitorRange) (map[int]BalanceMonitorChannelQuota, error) {
	out := make(map[int]BalanceMonitorChannelQuota, len(channelIds))
	if len(channelIds) == 0 || len(ranges) == 0 {
		return out, nil
	}
	rangeConds := make([]string, 0, len(ranges))
	rangeArgs := make([]any, 0, len(ranges)*2)
	for _, r := range ranges {
		rangeConds = append(rangeConds, "(created_at >= ? AND created_at < ?)")
		rangeArgs = append(rangeArgs, r.Start, r.End)
	}
	rangeWhere := strings.Join(rangeConds, " OR ")
	var usdUsers []int
	if err := DB.Model(&USDAccount{}).Pluck("user_id", &usdUsers).Error; err != nil {
		return nil, err
	}
	const chunkSize = 200
	for start := 0; start < len(channelIds); start += chunkSize {
		end := min(start+chunkSize, len(channelIds))
		chunk := channelIds[start:end]
		var rows []BalanceMonitorChannelQuota
		err := LOG_DB.Table("logs").
			Select("channel_id, COALESCE(SUM(CASE WHEN type = ? THEN quota ELSE -quota END), 0) AS quota, COALESCE(SUM(CASE WHEN type = ? THEN 1 ELSE 0 END), 0) AS requests, COALESCE(SUM(CASE WHEN type = ? AND quota = 0 AND user_id IN ? THEN 1 ELSE 0 END), 0) AS usd_requests",
				LogTypeConsume, LogTypeConsume, LogTypeConsume, usdUsers).
			Where("type IN ?", []int{LogTypeConsume, LogTypeRefund}).
			Where("channel_id IN ?", chunk).
			Where(rangeWhere, rangeArgs...).
			Group("channel_id").
			Scan(&rows).Error
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			item := out[row.ChannelId]
			item.ChannelId = row.ChannelId
			item.Quota += row.Quota
			item.Requests += row.Requests
			item.USDRequests += row.USDRequests
			out[row.ChannelId] = item
		}
	}

	// 美元金额只写在日志的 other 里。逐个渠道汇总，数据库就不用带着整段 other 按渠道排序。
	var usdUnits string
	switch common.LogDatabaseType() {
	case common.DatabaseTypePostgreSQL:
		// 按文本取数，比把每行 other 解析成 JSON 快一倍。
		usdUnits = `RTRIM(SPLIT_PART(SPLIT_PART(other, '"usd_calculated_units":', 2), ',', 1), '} ')::bigint`
	case common.DatabaseTypeClickHouse:
		usdUnits = "JSONExtractInt(other, 'usd_calculated_units')"
	default: // MySQL、SQLite。MySQL 会把 JSON 数值按浮点求和，先转成整数。
		usdUnits = "CAST(JSON_EXTRACT(other, '$.usd_calculated_units') AS SIGNED)"
	}
	for id, item := range out {
		if item.USDRequests == 0 {
			continue
		}
		err := LOG_DB.Table("logs").
			Select("COALESCE(SUM("+usdUnits+"), 0)").
			Where("type = ? AND quota = 0 AND channel_id = ?", LogTypeConsume, id).
			Where("user_id IN ?", usdUsers).
			Where(rangeWhere, rangeArgs...).
			Where("other LIKE ?", `%"usd_calculated_units":%`).
			Scan(&item.USDUnits).Error
		if err != nil {
			return nil, err
		}
		out[id] = item
	}
	return out, nil
}

// DeleteBalanceMonitorSnapshotsBefore 清理过期采样，避免表无限增长。
func DeleteBalanceMonitorSnapshotsBefore(ts int64) (int64, error) {
	result := DB.Where("ts < ?", ts).Delete(&BalanceMonitorSnapshot{})
	return result.RowsAffected, result.Error
}
