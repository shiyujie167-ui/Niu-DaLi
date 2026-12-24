package controller

import (
	"errors"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"

	"github.com/gin-gonic/gin"
)

// 余额监控：仅管理员可见。上游凭据只用于服务端采样，永远不会返回给前端。

const (
	balanceMonitorDefaultWindowSeconds = 24 * 60 * 60
	// 采样只保留 balanceMonitorSnapshotTTL（30 天），再长的时间段也没有数据可算。
	balanceMonitorMaxWindowSeconds  = balanceMonitorSnapshotTTL
	balanceMonitorFreshSeconds      = 2 * model.BalanceMonitorSampleIntervalSeconds
	balanceMonitorMinCoveredSeconds = 30 * 60
	// 美元客户每消费 1 美元计 6.65 元收入，即给美元客户定折扣时用的结算汇率：
	// 美元折扣 = 人民币售价 ÷ 6.65。两处用同一个数，同一渠道上人民币客户和美元客户的
	// 毛利才能直接比较。它不随站内汇率变化，结算汇率调整时要一起改。
	balanceMonitorCnyPerBilledUSD = 6.65
)

type balanceMonitorSnapshotView struct {
	Ts        int64   `json:"ts"`
	Ok        bool    `json:"ok"`
	Balance   float64 `json:"balance"`
	Currency  string  `json:"currency"`
	LatencyMs int     `json:"latency_ms"`
	Error     string  `json:"error,omitempty"`
}

type balanceMonitorChannelView struct {
	ChannelId int     `json:"channel_id"`
	Name      string  `json:"name"`
	Type      int     `json:"type"`
	Status    int     `json:"status"`
	Quota     int64   `json:"quota"`
	Requests  int64   `json:"requests"`
	Revenue   float64 `json:"revenue_cny"`
	// RevenueUsd 是美元客户付的部分，已按固定价折进 Revenue。
	RevenueUsd float64 `json:"revenue_usd"`
}

type balanceMonitorWindowView struct {
	Start        int64                       `json:"start"`
	End          int64                       `json:"end"`
	Hours        float64                     `json:"hours"`
	Available    bool                        `json:"available"`
	Reason       string                      `json:"reason,omitempty"`
	RevenueCny   float64                     `json:"revenue_cny"`
	RevenueUsd   float64                     `json:"revenue_usd"` // 已折进 RevenueCny
	CostCny      float64                     `json:"cost_cny"`
	ProfitCny    float64                     `json:"profit_cny"`
	TopUpCny     float64                     `json:"topup_cny"`
	Margin       float64                     `json:"margin"`
	CoveredHours float64                     `json:"covered_hours"`
	Full         bool                        `json:"full"`
	Requests     int64                       `json:"requests"`
	Samples      int                         `json:"samples"`
	Channels     []balanceMonitorChannelView `json:"channels,omitempty"`
}

type balanceMonitorSiteView struct {
	Id        int     `json:"id"`
	Name      string  `json:"name"`
	BaseUrl   string  `json:"base_url"`
	Kind      string  `json:"kind"`
	Unit      string  `json:"unit"`
	CnyPerUsd float64 `json:"cny_per_usd"`
	Remark    string  `json:"remark,omitempty"`
	Enabled   bool    `json:"enabled"`
	UserId    int     `json:"user_id"`
	HasToken  bool    `json:"has_token"`
	HasCookie bool    `json:"has_cookie"`
	// CredentialExpiresAt 是保存的 Sub2API 登录令牌的过期时间，凭据不是登录令牌时为 0。
	CredentialExpiresAt int64                       `json:"credential_expires_at"`
	AlertThreshold      float64                     `json:"alert_threshold"`
	AlertRepeatMinutes  int                         `json:"alert_repeat_minutes"`
	Alerting            bool                        `json:"alerting"`
	ChannelIds          []int                       `json:"channel_ids"`
	CreatedTime         int64                       `json:"created_time"`
	UpdatedTime         int64                       `json:"updated_time"`
	Latest              *balanceMonitorSnapshotView `json:"latest,omitempty"`
	Window              *balanceMonitorWindowView   `json:"window"`
}

type balanceMonitorStateView struct {
	Currency       string                    `json:"currency"`
	ExchangeRate   float64                   `json:"exchange_rate"`
	CnyPerUsd      float64                   `json:"cny_per_billed_usd"` // 美元收入折人民币的固定价
	QuotaPerUnit   float64                   `json:"quota_per_unit"`
	SampleInterval int                       `json:"sample_interval"`
	UpdatedAt      int64                     `json:"updated_at"`
	StartTimestamp int64                     `json:"start_timestamp"`
	EndTimestamp   int64                     `json:"end_timestamp"`
	Totals         balanceMonitorTotalsView  `json:"totals"`
	Sites          []*balanceMonitorSiteView `json:"sites"`
}

type balanceMonitorTotalsView struct {
	BalanceCny   float64 `json:"balance_cny"`
	RevenueCny   float64 `json:"revenue_cny"`
	RevenueUsd   float64 `json:"revenue_usd"` // 已折进 RevenueCny
	CostCny      float64 `json:"cost_cny"`
	ProfitCny    float64 `json:"profit_cny"`
	TopUpCny     float64 `json:"topup_cny"`
	Sites        int     `json:"sites"`
	Online       int     `json:"online"`
	CoveredHours float64 `json:"covered_hours"`
}

type balanceMonitorSiteRequest struct {
	Name    string `json:"name"`
	BaseUrl string `json:"base_url"`
	Kind    string `json:"kind"`
	Unit    string `json:"unit"`
	// CnyPerUsd 不传时保留原值（绑定渠道时只改渠道），传 0 改回按站内汇率算。
	CnyPerUsd        *float64 `json:"cny_per_usd"`
	AccessToken      string   `json:"access_token"`
	Cookie           string   `json:"cookie"`
	UserId           int      `json:"user_id"`
	ChannelIds       []int    `json:"channel_ids"`
	Enabled          *bool    `json:"enabled"`
	Remark           string   `json:"remark"`
	ClearCredentials bool     `json:"clear_credentials"`
}

func balanceMonitorSnapshotToView(snapshot *model.BalanceMonitorSnapshot) *balanceMonitorSnapshotView {
	if snapshot == nil {
		return nil
	}
	return &balanceMonitorSnapshotView{
		Ts:        snapshot.Ts,
		Ok:        snapshot.Ok,
		Balance:   balanceMonitorRound(snapshot.Balance),
		Currency:  snapshot.Currency,
		LatencyMs: snapshot.LatencyMs,
		Error:     snapshot.Error,
	}
}

// balanceMonitorParseRange 读取查询参数 start_timestamp / end_timestamp（秒）。
// 缺省是截至现在的 24 小时；结束时间不晚于现在，开始时间不早于结束前 30 天，
// 开始不早于结束时退回结束前 24 小时。
func balanceMonitorParseRange(c *gin.Context, now int64) (start, end int64) {
	end = now
	if parsed, err := strconv.ParseInt(c.Query("end_timestamp"), 10, 64); err == nil && parsed > 0 && parsed < now {
		end = parsed
	}
	start = end - balanceMonitorDefaultWindowSeconds
	if parsed, err := strconv.ParseInt(c.Query("start_timestamp"), 10, 64); err == nil && parsed > 0 && parsed < end {
		start = parsed
	}
	return max(start, end-balanceMonitorMaxWindowSeconds), end
}

// balanceMonitorBuildWindow 计算 [start, end] 时间段内的收入、上游成本与毛利。
// 收入来自绑定渠道的净消费（type=2 消费减去 type=6 退款，含美元客户），成本来自
// 上游余额的下降；两者都只统计真实有采样覆盖的时间段。充值那一段的余额是上涨的，
// 看不出同时用掉了多少，按其余时间段的成本与收入之比补算。latest 是最近一次采样
// （含失败），用来区分"采样在跑但失败"和"采样任务停了"；只有截至现在的时间段
// 才要求最近的采样够新，查过去的时间段不受之后采样的影响。
func balanceMonitorBuildWindow(site *model.BalanceMonitorSite, channelIds []int, start, end, now int64, latest *model.BalanceMonitorSnapshot, withChannels bool) *balanceMonitorWindowView {
	hours := float64(end-start) / 3600
	view := &balanceMonitorWindowView{Start: start, End: end, Hours: balanceMonitorRound(hours)}
	if len(channelIds) == 0 {
		view.Reason = "no_channels"
		return view
	}
	spend, err := model.GetBalanceMonitorSpend(site.Id, start, end)
	if err != nil {
		view.Reason = "load_failed"
		return view
	}
	view.Samples = spend.Samples
	live := now-end <= int64(balanceMonitorFreshSeconds)
	if spend.Samples < 2 || (live && now-spend.LastTs > int64(balanceMonitorFreshSeconds)) {
		switch {
		case live && latest != nil && !latest.Ok && now-latest.Ts <= int64(balanceMonitorFreshSeconds):
			view.Reason = "latest_sample_failed"
		case spend.Samples < 2:
			view.Reason = "not_enough_samples"
		default:
			view.Reason = "stale_sample"
		}
		return view
	}
	if spend.Covered < balanceMonitorMinCoveredSeconds {
		view.Reason = "insufficient_coverage"
		return view
	}

	// 收入只统计成本实际覆盖的时间段，避免采样空档里的消费只有收入没有成本。
	quotaByChannel, err := model.SumBalanceMonitorChannelQuota(channelIds, spend.Ranges)
	if err != nil {
		view.Reason = "load_failed"
		return view
	}

	var total model.BalanceMonitorChannelQuota
	for _, quota := range quotaByChannel {
		total.Quota += quota.Quota
		total.USDUnits += quota.USDUnits
		total.Requests += quota.Requests
	}
	revenue := balanceMonitorRevenue(total)
	cost, topUp := spend.Spend, spend.TopUp
	if len(spend.TopUpRanges) > 0 {
		topUpQuotaByChannel, err := model.SumBalanceMonitorChannelQuota(channelIds, spend.TopUpRanges)
		if err != nil {
			view.Reason = "load_failed"
			return view
		}
		var hiddenUsage model.BalanceMonitorChannelQuota
		for _, quota := range topUpQuotaByChannel {
			hiddenUsage.Quota += quota.Quota
			hiddenUsage.USDUnits += quota.USDUnits
		}
		topUpRevenue := balanceMonitorRevenue(hiddenUsage)
		measuredRevenue := balanceMonitorRevenue(model.BalanceMonitorChannelQuota{
			Quota:    total.Quota - hiddenUsage.Quota,
			USDUnits: total.USDUnits - hiddenUsage.USDUnits,
		})
		if topUpRevenue > 0 && measuredRevenue > 0 {
			// 补算额不超过实测成本，避免其余时间段收入很少时被成倍放大。
			hidden := spend.Spend * min(1, topUpRevenue/measuredRevenue)
			cost += hidden
			topUp += hidden
		}
	}

	view.Available = true
	view.RevenueCny = balanceMonitorRound(revenue)
	view.RevenueUsd = balanceMonitorRound(float64(total.USDUnits) / relaycommon.USDQuotaPerUnit)
	view.CostCny = balanceMonitorRound(cost)
	view.ProfitCny = balanceMonitorRound(revenue - cost)
	view.TopUpCny = balanceMonitorRound(topUp)
	view.Requests = total.Requests
	view.CoveredHours = balanceMonitorRound(float64(spend.Covered) / 3600)
	view.Full = view.CoveredHours >= hours*0.9
	if revenue > 0 {
		// 页面按百分比显示一位小数，这里多留两位，否则 19.6% 会显示成 20.0%。
		view.Margin = math.Round((revenue-cost)/revenue*10000) / 10000
	}

	if withChannels {
		view.Channels = balanceMonitorBuildChannels(channelIds, quotaByChannel)
	}
	return view
}

// balanceMonitorRevenue 把净消费折成人民币收入。
func balanceMonitorRevenue(quota model.BalanceMonitorChannelQuota) float64 {
	quotaPerUnit := common.QuotaPerUnit
	if quotaPerUnit <= 0 {
		quotaPerUnit = 500000
	}
	return float64(quota.Quota)/quotaPerUnit*balanceMonitorCNYRate() +
		float64(quota.USDUnits)/relaycommon.USDQuotaPerUnit*balanceMonitorCnyPerBilledUSD
}

func balanceMonitorBuildChannels(channelIds []int, quotaByChannel map[int]model.BalanceMonitorChannelQuota) []balanceMonitorChannelView {
	channels, err := model.GetChannelsByIds(channelIds)
	channelMap := make(map[int]*model.Channel, len(channels))
	if err == nil {
		for _, channel := range channels {
			channelMap[channel.Id] = channel
		}
	}
	out := make([]balanceMonitorChannelView, 0, len(channelIds))
	for _, id := range channelIds {
		item := balanceMonitorChannelView{ChannelId: id}
		if channel, ok := channelMap[id]; ok {
			item.Name = channel.Name
			item.Type = channel.Type
			item.Status = channel.Status
		}
		if quota, ok := quotaByChannel[id]; ok {
			item.Quota = quota.Quota
			item.Requests = quota.Requests
			item.Revenue = balanceMonitorRound(balanceMonitorRevenue(quota))
			item.RevenueUsd = balanceMonitorRound(float64(quota.USDUnits) / relaycommon.USDQuotaPerUnit)
		}
		out = append(out, item)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Revenue != out[j].Revenue {
			return out[i].Revenue > out[j].Revenue
		}
		return out[i].ChannelId < out[j].ChannelId
	})
	return out
}

// balanceMonitorBuildSiteView 生成上游卡片，毛利按 [start, end] 时间段计算；withChannels 时附上各渠道的收入。
func balanceMonitorBuildSiteView(site *model.BalanceMonitorSite, latest *model.BalanceMonitorSnapshot, now, start, end int64, withChannels bool) *balanceMonitorSiteView {
	view := &balanceMonitorSiteView{
		Id:                  site.Id,
		Name:                site.Name,
		BaseUrl:             site.BaseUrl,
		Kind:                site.Kind,
		Unit:                site.Unit,
		CnyPerUsd:           site.CnyPerUsd,
		Remark:              site.Remark,
		Enabled:             site.Enabled,
		UserId:              site.UserId,
		HasToken:            site.AccessToken != "",
		HasCookie:           site.Cookie != "",
		CredentialExpiresAt: balanceMonitorSessionTokenExpiry(strings.TrimSpace(site.AccessToken)),
		AlertThreshold:      site.AlertThreshold,
		AlertRepeatMinutes:  site.AlertRepeatMinutes,
		Alerting:            site.AlertedAt > 0,
		ChannelIds:          site.GetChannelIds(),
		CreatedTime:         site.CreatedTime,
		UpdatedTime:         site.UpdatedTime,
		Latest:              balanceMonitorSnapshotToView(latest),
	}
	view.Window = balanceMonitorBuildWindow(site, view.ChannelIds, start, end, now, latest, withChannels)
	return view
}

// balanceMonitorBuildDefaultSiteView 生成保存上游后返回的卡片，毛利按最近 24 小时计算。
func balanceMonitorBuildDefaultSiteView(site *model.BalanceMonitorSite) *balanceMonitorSiteView {
	now := common.GetTimestamp()
	return balanceMonitorBuildSiteView(site, nil, now, now-balanceMonitorDefaultWindowSeconds, now, false)
}

// GetBalanceMonitorState 返回总览：每个上游的最新余额与所选时间段（默认最近 24 小时）的毛利。
func GetBalanceMonitorState(c *gin.Context) {
	sites, err := model.GetBalanceMonitorSites()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	now := common.GetTimestamp()
	start, end := balanceMonitorParseRange(c, now)
	ids := make([]int, 0, len(sites))
	for _, site := range sites {
		ids = append(ids, site.Id)
	}
	latestMap, err := model.GetBalanceMonitorLatestSnapshots(ids)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	state := balanceMonitorStateView{
		Currency:       "CNY",
		ExchangeRate:   balanceMonitorCNYRate(),
		CnyPerUsd:      balanceMonitorCnyPerBilledUSD,
		QuotaPerUnit:   common.QuotaPerUnit,
		SampleInterval: model.BalanceMonitorSampleIntervalSeconds,
		UpdatedAt:      now,
		StartTimestamp: start,
		EndTimestamp:   end,
		Sites:          make([]*balanceMonitorSiteView, 0, len(sites)),
	}
	for _, site := range sites {
		view := balanceMonitorBuildSiteView(site, latestMap[site.Id], now, start, end, false)
		if latest := view.Latest; site.Enabled && latest != nil && latest.Ok && now-latest.Ts <= int64(balanceMonitorFreshSeconds) {
			state.Totals.Online++
			state.Totals.BalanceCny += latest.Balance
		}
		if window := view.Window; window.Available {
			state.Totals.RevenueCny += window.RevenueCny
			state.Totals.RevenueUsd += window.RevenueUsd
			state.Totals.CostCny += window.CostCny
			state.Totals.ProfitCny += window.ProfitCny
			state.Totals.TopUpCny += window.TopUpCny
			if window.CoveredHours > state.Totals.CoveredHours {
				state.Totals.CoveredHours = window.CoveredHours
			}
		}
		state.Sites = append(state.Sites, view)
	}
	state.Totals.Sites = len(sites)
	state.Totals.BalanceCny = balanceMonitorRound(state.Totals.BalanceCny)
	state.Totals.RevenueCny = balanceMonitorRound(state.Totals.RevenueCny)
	state.Totals.RevenueUsd = balanceMonitorRound(state.Totals.RevenueUsd)
	state.Totals.CostCny = balanceMonitorRound(state.Totals.CostCny)
	state.Totals.ProfitCny = balanceMonitorRound(state.Totals.ProfitCny)
	state.Totals.TopUpCny = balanceMonitorRound(state.Totals.TopUpCny)
	common.ApiSuccess(c, state)
}

// GetBalanceMonitorSiteDetail 返回单个上游在所选时间段内的采样历史与毛利。
func GetBalanceMonitorSiteDetail(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiErrorMsg(c, "无效的上游 ID")
		return
	}
	site, err := model.GetBalanceMonitorSiteById(id)
	if err != nil {
		common.ApiErrorMsg(c, "上游不存在")
		return
	}
	now := common.GetTimestamp()
	start, end := balanceMonitorParseRange(c, now)
	snapshots, err := model.GetBalanceMonitorSnapshots(site.Id, start, end)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	latestMap, err := model.GetBalanceMonitorLatestSnapshots([]int{site.Id})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	view := balanceMonitorBuildSiteView(site, latestMap[site.Id], now, start, end, true)
	history := make([]*balanceMonitorSnapshotView, 0, len(snapshots))
	for _, snapshot := range snapshots {
		history = append(history, balanceMonitorSnapshotToView(snapshot))
	}
	common.ApiSuccess(c, gin.H{
		"site":            view,
		"history":         history,
		"start_timestamp": start,
		"end_timestamp":   end,
		"currency":        "CNY",
		"exchange_rate":   balanceMonitorCNYRate(),
		"quota_per_unit":  common.QuotaPerUnit,
		"sample_interval": model.BalanceMonitorSampleIntervalSeconds,
	})
}

// balanceMonitorParseCredential 支持两种粘贴格式：
//  1. 书签生成的 JSON：{"access_token":"...","cookie":"...","user_id":123}
//  2. 裸令牌，直接作为 access_token 使用。
func balanceMonitorParseCredential(raw string) (token, cookie string, userId int, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", 0, nil
	}
	if strings.HasPrefix(raw, "{") {
		var payload struct {
			AccessToken string `json:"access_token"`
			Token       string `json:"token"`
			Cookie      string `json:"cookie"`
			UserId      int    `json:"user_id"`
			UserIdSnake int    `json:"userId"`
		}
		if err := common.UnmarshalJsonStr(raw, &payload); err != nil {
			return "", "", 0, errors.New("粘贴的 JSON 无法解析")
		}
		token = payload.AccessToken
		if token == "" {
			token = payload.Token
		}
		cookie = payload.Cookie
		userId = payload.UserId
		if userId == 0 {
			userId = payload.UserIdSnake
		}
		if token == "" && cookie == "" {
			return "", "", 0, errors.New("粘贴的 JSON 里没有 token 或 cookie")
		}
		return token, cookie, userId, nil
	}
	return raw, "", 0, nil
}

func balanceMonitorValidateSiteRequest(req *balanceMonitorSiteRequest) error {
	req.Name = strings.TrimSpace(req.Name)
	req.BaseUrl = strings.TrimRight(strings.TrimSpace(req.BaseUrl), "/")
	req.Kind = strings.ToLower(strings.TrimSpace(req.Kind))
	req.Unit = strings.ToLower(strings.TrimSpace(req.Unit))
	if req.Name == "" {
		return errors.New("请填写名称")
	}
	if len([]rune(req.Name)) > 64 {
		return errors.New("名称最多 64 个字符")
	}
	if req.BaseUrl == "" {
		return errors.New("请填写上游地址")
	}
	parsed, err := url.Parse(req.BaseUrl)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return errors.New("上游地址必须是完整的 http(s) URL")
	}
	req.BaseUrl = strings.TrimRight(parsed.String(), "/")
	switch req.Kind {
	case model.BalanceMonitorKindSub2API, model.BalanceMonitorKindNewAPI, model.BalanceMonitorKindOneAPI, model.BalanceMonitorKindGeneric:
	case "":
		req.Kind = model.BalanceMonitorKindGeneric
	default:
		return errors.New("不支持的上游类型")
	}
	switch req.Unit {
	case "cny", "usd":
	case "":
		req.Unit = "cny"
	default:
		return errors.New("金额单位只能是 CNY 或 USD")
	}
	if req.CnyPerUsd != nil && (*req.CnyPerUsd < 0 || *req.CnyPerUsd > 1000) {
		return errors.New("充值价要在 0 到 1000 元之间")
	}
	return nil
}

func balanceMonitorFilterChannelIds(ids []int) []int {
	if len(ids) == 0 {
		return []int{}
	}
	unique := make(map[int]struct{}, len(ids))
	cleaned := make([]int, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := unique[id]; ok {
			continue
		}
		unique[id] = struct{}{}
		cleaned = append(cleaned, id)
	}
	if len(cleaned) == 0 {
		return []int{}
	}
	channels, err := model.GetChannelsByIds(cleaned)
	if err != nil {
		return cleaned
	}
	exists := make(map[int]struct{}, len(channels))
	for _, channel := range channels {
		exists[channel.Id] = struct{}{}
	}
	out := make([]int, 0, len(cleaned))
	for _, id := range cleaned {
		if _, ok := exists[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

type balanceMonitorLoginRequest struct {
	BaseUrl  string `json:"base_url"`
	Kind     string `json:"kind"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// LoginBalanceMonitorSite 用管理员填写的上游账号密码登录 New API / One API 上游，
// 返回上游生成的系统访问令牌和用户 ID，由前端填进凭据。密码不保存、不记录。
func LoginBalanceMonitorSite(c *gin.Context) {
	var req balanceMonitorLoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorMsg(c, "请求体格式不正确")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	parsed, err := url.Parse(strings.TrimSpace(req.BaseUrl))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		common.ApiErrorMsg(c, "上游地址必须是完整的 http(s) URL")
		return
	}
	switch strings.ToLower(strings.TrimSpace(req.Kind)) {
	case model.BalanceMonitorKindNewAPI, model.BalanceMonitorKindOneAPI:
	default:
		common.ApiErrorMsg(c, "只有 New API 和 One API 上游支持账号密码一键获取，其他类型请粘贴凭据")
		return
	}
	if req.Username == "" || req.Password == "" {
		common.ApiErrorMsg(c, "请填写上游账号和密码")
		return
	}
	baseUrl := strings.TrimRight(parsed.String(), "/")
	token, userId, err := balanceMonitorLoginNewAPI(c.Request.Context(), baseUrl, req.Username, req.Password)
	recordManageAudit(c, "balance_monitor.site.login", map[string]any{"base_url": baseUrl, "username": req.Username, "success": err == nil})
	if err != nil {
		common.ApiErrorMsg(c, err.Error())
		return
	}
	common.ApiSuccess(c, gin.H{"access_token": token, "user_id": userId})
}

func CreateBalanceMonitorSite(c *gin.Context) {
	var req balanceMonitorSiteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorMsg(c, "请求体格式不正确")
		return
	}
	if err := balanceMonitorValidateSiteRequest(&req); err != nil {
		common.ApiErrorMsg(c, err.Error())
		return
	}
	token, cookie, userId, err := balanceMonitorParseCredential(req.AccessToken)
	if err != nil {
		common.ApiErrorMsg(c, err.Error())
		return
	}
	if req.Cookie != "" {
		cookie = req.Cookie
	}
	if req.UserId > 0 {
		userId = req.UserId
	}
	// Sub2API 可以不填凭据，采样时用绑定渠道的 API Key 查余额。
	if token == "" && cookie == "" && req.Kind != model.BalanceMonitorKindSub2API {
		common.ApiErrorMsg(c, "请粘贴上游登录令牌或 Cookie")
		return
	}
	duplicated, err := model.IsBalanceMonitorSiteNameDuplicated(0, req.Name)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if duplicated {
		common.ApiErrorMsg(c, "已有同名上游")
		return
	}
	site := &model.BalanceMonitorSite{
		Name:        req.Name,
		BaseUrl:     req.BaseUrl,
		Kind:        req.Kind,
		Unit:        req.Unit,
		AccessToken: token,
		Cookie:      cookie,
		UserId:      userId,
		Remark:      strings.TrimSpace(req.Remark),
		Enabled:     true,
	}
	if req.Enabled != nil {
		site.Enabled = *req.Enabled
	}
	if req.CnyPerUsd != nil {
		site.CnyPerUsd = *req.CnyPerUsd
	}
	if err := site.SetChannelIds(balanceMonitorFilterChannelIds(req.ChannelIds)); err != nil {
		common.ApiError(c, err)
		return
	}
	if err := site.Insert(); err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAudit(c, "balance_monitor.site.create", map[string]any{"site_id": site.Id, "name": site.Name})
	common.ApiSuccess(c, balanceMonitorBuildDefaultSiteView(site))
}

func UpdateBalanceMonitorSite(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiErrorMsg(c, "无效的上游 ID")
		return
	}
	site, err := model.GetBalanceMonitorSiteById(id)
	if err != nil {
		common.ApiErrorMsg(c, "上游不存在")
		return
	}
	var req balanceMonitorSiteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorMsg(c, "请求体格式不正确")
		return
	}
	if err := balanceMonitorValidateSiteRequest(&req); err != nil {
		common.ApiErrorMsg(c, err.Error())
		return
	}
	duplicated, err := model.IsBalanceMonitorSiteNameDuplicated(site.Id, req.Name)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if duplicated {
		common.ApiErrorMsg(c, "已有同名上游")
		return
	}
	site.Name = req.Name
	site.BaseUrl = req.BaseUrl
	site.Kind = req.Kind
	site.Unit = req.Unit
	site.Remark = strings.TrimSpace(req.Remark)
	if req.Enabled != nil {
		site.Enabled = *req.Enabled
	}
	if req.CnyPerUsd != nil {
		site.CnyPerUsd = *req.CnyPerUsd
	}
	if req.ClearCredentials {
		site.AccessToken = ""
		site.Cookie = ""
		site.UserId = 0
	} else {
		if token, cookie, userId, parseErr := balanceMonitorParseCredential(req.AccessToken); parseErr != nil {
			common.ApiErrorMsg(c, parseErr.Error())
			return
		} else {
			// 只覆盖本次粘贴里出现的凭据；只粘贴令牌时保留已保存的 Cookie，
			// 否则 new-api 上游失去自动刷新能力。整体清空请用 clear_credentials。
			if token != "" {
				site.AccessToken = token
			}
			if cookie != "" {
				site.Cookie = cookie
			}
			if userId > 0 {
				site.UserId = userId
			}
		}
		if req.Cookie != "" {
			site.Cookie = req.Cookie
		}
		if req.UserId > 0 {
			site.UserId = req.UserId
		}
	}
	if err := site.SetChannelIds(balanceMonitorFilterChannelIds(req.ChannelIds)); err != nil {
		common.ApiError(c, err)
		return
	}
	if err := site.Update(balanceMonitorCNYRate()); err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAudit(c, "balance_monitor.site.update", map[string]any{"site_id": site.Id, "name": site.Name})
	common.ApiSuccess(c, balanceMonitorBuildDefaultSiteView(site))
}

func DeleteBalanceMonitorSite(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiErrorMsg(c, "无效的上游 ID")
		return
	}
	site, err := model.GetBalanceMonitorSiteById(id)
	if err != nil {
		common.ApiErrorMsg(c, "上游不存在")
		return
	}
	if err := model.DeleteBalanceMonitorSiteById(id); err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAudit(c, "balance_monitor.site.delete", map[string]any{"site_id": id, "name": site.Name})
	common.ApiSuccess(c, gin.H{"id": id})
}

// RefreshBalanceMonitor 立即采样：带 site_id 时只采样该上游，否则全量采样。
func RefreshBalanceMonitor(c *gin.Context) {
	var req struct {
		SiteId int `json:"site_id"`
	}
	_ = c.ShouldBindJSON(&req)
	if req.SiteId > 0 {
		site, err := model.GetBalanceMonitorSiteById(req.SiteId)
		if err != nil {
			common.ApiErrorMsg(c, "上游不存在")
			return
		}
		snapshot := balanceMonitorSampleSite(c.Request.Context(), site)
		common.ApiSuccess(c, gin.H{
			"site_id":  site.Id,
			"snapshot": balanceMonitorSnapshotToView(snapshot),
		})
		return
	}
	summary, err := balanceMonitorSampleAll(c.Request.Context())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, summary)
}

// GetBalanceMonitorChannels 返回可绑定到上游的本站渠道列表（含已绑定的）。
func GetBalanceMonitorChannels(c *gin.Context) {
	channels, err := model.GetAllChannels(0, 0, true, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	type channelOption struct {
		Id     int    `json:"id"`
		Name   string `json:"name"`
		Type   int    `json:"type"`
		Status int    `json:"status"`
		Group  string `json:"group"`
	}
	options := make([]channelOption, 0, len(channels))
	for _, channel := range channels {
		options = append(options, channelOption{
			Id:     channel.Id,
			Name:   channel.Name,
			Type:   channel.Type,
			Status: channel.Status,
			Group:  channel.Group,
		})
	}
	sort.SliceStable(options, func(i, j int) bool { return options[i].Id < options[j].Id })
	common.ApiSuccess(c, options)
}
