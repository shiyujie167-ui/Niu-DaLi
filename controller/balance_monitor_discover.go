package controller

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"golang.org/x/net/publicsuffix"
)

// 余额监控自动发现：每轮定时采样后，按启用中的渠道把上游补进余额监控，新站点从下一轮开始采样。
//
//   - 渠道的主机和某个站点的地址、或这个站点已绑定渠道的地址相同，就是同一个上游：
//     只把渠道补绑到这个站点（收入和备用 Key 都算进去），不新建站点。同一个主机有两个以上站点时
//     （多半是同一上游的不同账号），不知道渠道用的是哪个账号的 Key，不自动绑定。
//   - 渠道的主域名已经有站点、只是主机不同（如 image.x.com 与 api.x.com），可能是同一家的另一套系统，
//     不自动绑定也不新建，留给管理员决定。管理员删除过的上游也不会被自动加回来。
//   - 其余上游只用两个不带 Key 的公开接口识别：Sub2API 的 /api/v1/settings/public，
//     New API / One API 的 /api/status。识别出来就建站点。Sub2API 站点不存凭据，采样时用绑定渠道
//     当前的 Key 查余额，不会因为令牌过期而断；New API 站点也先用渠道的 Key 查，上游没有
//     为 Key 开启“允许查询用户额度”时，要管理员在编辑里一键获取访问令牌（系统访问令牌不会过期）。
//     认不出的上游 6 小时后再试。

const balanceMonitorDiscoverRetrySeconds = 6 * 60 * 60

// balanceMonitorDiscoverMisses 记住认不出的上游（主域名 → 下次再试的时间），不用每 5 分钟探测一遍。
var balanceMonitorDiscoverMisses sync.Map

// balanceMonitorHost 返回地址的主机（小写，非默认端口时带上端口），解析不了时返回空串。
func balanceMonitorHost(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if port == "" || (parsed.Scheme == "https" && port == "443") || (parsed.Scheme == "http" && port == "80") {
		return host
	}
	return net.JoinHostPort(host, port)
}

// balanceMonitorUpstreamKey 是自动发现区分上游的标识：有主域名的取主域名（api.x.com 和 www.x.com
// 算同一家）；IP 地址和单段主机名没有主域名，同一台机器的不同端口可能是不同的服务，取主机加端口。
func balanceMonitorUpstreamKey(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	if domain, err := publicsuffix.EffectiveTLDPlusOne(strings.ToLower(parsed.Hostname())); err == nil {
		return domain
	}
	return balanceMonitorHost(rawURL)
}

// balanceMonitorDetectKind 只访问不带 Key 的公开接口，判断上游是 Sub2API 还是 New API / One API，
// 都不是时返回空串。
func balanceMonitorDetectKind(ctx context.Context, origin string) string {
	probe := &model.BalanceMonitorSite{BaseUrl: origin}
	if resp, err := balanceMonitorRequest(ctx, probe, http.MethodGet, "/api/v1/settings/public", nil); err == nil && resp.Status == http.StatusOK {
		if object, decodeErr := balanceMonitorDecode(resp.Body); decodeErr == nil {
			data, _ := object["data"].(map[string]any)
			if _, ok := data["registration_enabled"]; ok {
				return model.BalanceMonitorKindSub2API
			}
		}
	}
	if resp, err := balanceMonitorRequest(ctx, probe, http.MethodGet, "/api/status", nil); err == nil && resp.Status == http.StatusOK {
		if object, decodeErr := balanceMonitorDecode(resp.Body); decodeErr == nil {
			success, _ := object["success"].(bool)
			data, _ := object["data"].(map[string]any)
			if _, ok := data["quota_per_unit"]; success && ok {
				return model.BalanceMonitorKindNewAPI
			}
		}
	}
	return ""
}

// balanceMonitorDiscover 补绑新渠道、为还没监控的上游建站点，返回新建的站点数和补绑的渠道数。
// 出错只记日志，不影响后面的采样。
func balanceMonitorDiscover(ctx context.Context) (added, bound int) {
	sites, err := model.GetBalanceMonitorSitesWithDeleted()
	if err != nil {
		common.SysError(common.LogText("balance monitor discovery: failed to load sites: %s", err.Error()))
		return 0, 0
	}
	channels, err := model.GetEnabledChannelsWithBaseURL()
	if err != nil {
		common.SysError(common.LogText("balance monitor discovery: failed to load channels: %s", err.Error()))
		return 0, 0
	}

	// 管理员把哪些渠道归到哪个上游，以他的绑定为准：已绑定渠道的地址也算站点的地址。
	var boundIds []int
	for _, site := range sites {
		boundIds = append(boundIds, site.GetChannelIds()...)
	}
	boundBaseURLs := make(map[int]string, len(boundIds))
	if len(boundIds) > 0 {
		boundChannels, loadErr := model.GetChannelsByIds(boundIds)
		if loadErr != nil {
			common.SysError(common.LogText("balance monitor discovery: failed to load bound channels: %s", loadErr.Error()))
			return 0, 0
		}
		for _, channel := range boundChannels {
			// 只认渠道里实际填的地址；没填时用的是官方默认地址，不能算成这个上游的地址。
			if channel.BaseURL != nil && *channel.BaseURL != "" {
				boundBaseURLs[channel.Id] = *channel.BaseURL
			}
		}
	}
	liveSites := make(map[int]*model.BalanceMonitorSite, len(sites))
	siteByHost := make(map[string]*model.BalanceMonitorSite)
	boundToLive := make(map[int]struct{})
	liveUpstreams := make(map[string]struct{})
	deletedUpstreams := make(map[string]struct{})
	for _, site := range sites {
		urls := []string{site.BaseUrl}
		for _, id := range site.GetChannelIds() {
			if baseURL, ok := boundBaseURLs[id]; ok {
				urls = append(urls, baseURL)
			}
		}
		if site.DeletedAt.Valid {
			for _, rawURL := range urls {
				deletedUpstreams[balanceMonitorUpstreamKey(rawURL)] = struct{}{}
			}
			continue
		}
		liveSites[site.Id] = site
		for _, id := range site.GetChannelIds() {
			boundToLive[id] = struct{}{}
		}
		for _, rawURL := range urls {
			liveUpstreams[balanceMonitorUpstreamKey(rawURL)] = struct{}{}
			host := balanceMonitorHost(rawURL)
			if host == "" {
				continue
			}
			if other, ok := siteByHost[host]; !ok {
				siteByHost[host] = site
			} else if other != nil && other.Id != site.Id {
				siteByHost[host] = nil
			}
		}
	}

	toBind := make(map[int][]int)
	newUpstreams := make(map[string][]*model.Channel)
	var newKeys []string
	for _, channel := range channels {
		if _, ok := boundToLive[channel.Id]; ok || channel.BaseURL == nil {
			continue
		}
		host := balanceMonitorHost(*channel.BaseURL)
		if host == "" {
			continue
		}
		if site, ok := siteByHost[host]; ok {
			if site != nil {
				toBind[site.Id] = append(toBind[site.Id], channel.Id)
			}
			continue
		}
		key := balanceMonitorUpstreamKey(*channel.BaseURL)
		if _, ok := liveUpstreams[key]; ok {
			continue
		}
		if _, ok := deletedUpstreams[key]; ok {
			continue
		}
		if _, ok := newUpstreams[key]; !ok {
			newKeys = append(newKeys, key)
		}
		newUpstreams[key] = append(newUpstreams[key], channel)
	}

	siteIds := make([]int, 0, len(toBind))
	for id := range toBind {
		siteIds = append(siteIds, id)
	}
	sort.Ints(siteIds)
	for _, id := range siteIds {
		site := liveSites[id]
		if err := model.UpdateBalanceMonitorSiteChannelIds(id, append(site.GetChannelIds(), toBind[id]...)); err != nil {
			common.SysError(common.LogText("balance monitor discovery: failed to bind channels %v to site %d: %s", toBind[id], id, err.Error()))
			continue
		}
		bound += len(toBind[id])
		common.SysLog(common.LogText("balance monitor discovery: bound channels %v to site %d (%s)", toBind[id], id, site.Name))
	}

	now := common.GetTimestamp()
	webhook, secret := balanceMonitorFeishuSettings()
	for _, key := range newKeys {
		group := newUpstreams[key]
		first := group[0]
		// 任务被取消（实例退出或丢了租约）时直接停下，不能把没探测完的上游记成认不出。
		if ctx.Err() != nil {
			break
		}
		if retryAt, ok := balanceMonitorDiscoverMisses.Load(key); ok && now < retryAt.(int64) {
			continue
		}
		parsed, err := url.Parse(strings.TrimSpace(*first.BaseURL))
		if err != nil || parsed.Scheme == "" {
			continue
		}
		// 只做转发的子域名（如 direct.x.com）往往不提供公开接口，认不出时再试主域名。
		origins := []string{parsed.Scheme + "://" + parsed.Host}
		if hostname := strings.ToLower(parsed.Hostname()); key != hostname && !strings.Contains(key, ":") && net.ParseIP(hostname) == nil {
			origins = append(origins, parsed.Scheme+"://"+key)
		}
		kind, origin := "", ""
		for _, candidate := range origins {
			if kind = balanceMonitorDetectKind(ctx, candidate); kind != "" {
				origin = candidate
				break
			}
		}
		if kind == "" && ctx.Err() != nil {
			break
		}
		if kind == "" {
			balanceMonitorDiscoverMisses.Store(key, now+balanceMonitorDiscoverRetrySeconds)
			common.SysLog(common.LogText("balance monitor discovery: %s (channel #%d) is neither Sub2API nor New API, retrying in 6 hours", key, first.Id))
			continue
		}
		balanceMonitorDiscoverMisses.Delete(key)

		// 备注是 varchar(255)、名称是 64 个字符，渠道多或域名长时截短，免得 MySQL / PostgreSQL 拒绝写入。
		ids := make([]int, 0, len(group))
		labels := make([]string, 0, 10)
		for _, channel := range group {
			ids = append(ids, channel.Id)
			if len(labels) < cap(labels) {
				labels = append(labels, fmt.Sprintf("#%d", channel.Id))
			}
		}
		channelText := strings.Join(labels, "、")
		if len(group) > len(labels) {
			channelText += fmt.Sprintf(" 等 %d 个", len(group))
		}
		name := key
		if runes := []rune(name); len(runes) > 48 {
			name = string(runes[:48])
		}
		if duplicated, dupErr := model.IsBalanceMonitorSiteNameDuplicated(0, name); dupErr != nil || duplicated {
			name = fmt.Sprintf("%s #%d", name, first.Id)
		}
		site := &model.BalanceMonitorSite{
			Name:    name,
			BaseUrl: origin,
			Kind:    kind,
			Unit:    "cny",
			Enabled: true,
			Remark:  fmt.Sprintf("自动添加：渠道 %s 的上游。金额单位按人民币算，不对可以在编辑里改。", channelText),
		}
		if err := site.SetChannelIds(ids); err != nil {
			continue
		}
		if err := site.Insert(); err != nil {
			common.SysError(common.LogText("balance monitor discovery: failed to add %s: %s", key, err.Error()))
			continue
		}
		added++
		common.SysLog(common.LogText("balance monitor discovery: added site %d (%s, %s) for channels %v", site.Id, name, kind, ids))

		if webhook == "" {
			continue
		}
		text := fmt.Sprintf("【余额监控】自动添加了上游「%s」（Sub2API，渠道 %s），之后每 5 分钟用渠道的 Key 查一次余额。", name, channelText)
		if kind == model.BalanceMonitorKindNewAPI {
			text = fmt.Sprintf("【余额监控】自动添加了上游「%s」（New API，渠道 %s），之后每 5 分钟用渠道的 Key 查一次余额。查不到时，请在余额监控里编辑这个上游，用上游账号密码一键获取访问令牌。", name, channelText)
		}
		text += "\n时间：" + time.Unix(now, 0).In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05")
		if err := balanceMonitorSendFeishu(ctx, webhook, secret, text); err != nil {
			common.SysError(common.LogText("balance monitor discovery: failed to notify about site %d: %s", site.Id, err.Error()))
		}
	}
	return added, bound
}
