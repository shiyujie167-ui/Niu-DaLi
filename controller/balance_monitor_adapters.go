package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// 上游余额监控的采样与适配器实现。
//
// 适配器只读取上游公开的用户信息接口，不使用任何写接口：
//   - sub2api：GET /api/v1/auth/me（登录令牌）或 GET /v1/usage（API Key）；
//     凭据失效或没填时改用绑定渠道的 API Key 查 /v1/usage
//   - newapi / oneapi：GET /api/user/self（凭据过期时用 cookie 刷新一次）；
//     没填凭据时用绑定渠道的 API Key 查 /api/usage/token/
//   - generic：依次探测常见用户信息接口并深度查找余额字段
//
// 所有余额最终都换算成人民币：new-api 系为 quota ÷ quota_per_unit × 充值价，
// 没设充值价的上游按站内汇率算。

const (
	balanceMonitorUserAgent   = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	balanceMonitorRequestTime = 25 * time.Second
	balanceMonitorWorkers     = 4
	balanceMonitorSnapshotTTL = 30 * 24 * 60 * 60
)

var errBalanceMonitorNeedLogin = errors.New("凭据已失效，请重新获取上游登录令牌")

type balanceMonitorHTTPResponse struct {
	Status  int
	Body    []byte
	Headers http.Header
}

type balanceMonitorFetchResult struct {
	// Balance 已换算为人民币。
	Balance float64
	Used    *float64
	Note    string
}

var balanceMonitorGenericPaths = []string{
	"/api/user/self",
	"/api/user/info",
	"/api/v1/auth/me",
	"/api/v1/user",
	"/api/user/dashboard",
}

var balanceMonitorMoneyKeys = []string{
	"balance", "remain", "remaining", "available", "credit", "credits",
	"wallet", "total_balance", "remain_quota", "money", "amount", "funds",
}

func balanceMonitorRound(value float64) float64 {
	return math.Round(value*100) / 100
}

// balanceMonitorCNYRate 返回 USD → CNY 的汇率，优先使用站内配置。
func balanceMonitorCNYRate() float64 {
	rate := operation_setting.USDExchangeRate
	if rate <= 0 {
		rate = operation_setting.Price
	}
	if rate <= 0 {
		rate = 7.3
	}
	return rate
}

// balanceMonitorHTTPClient 选择访问上游的客户端。默认用带 SSRF 防护的客户端，它只放行常用端口；
// 上游地址和某个渠道同主机同端口时，转发本来就在连它，改用转发的客户端，
// 否则用特殊端口的上游（如 http://1.2.3.4:8889）能转发却查不了余额。
func balanceMonitorHTTPClient(baseURL string) *http.Client {
	protected := service.GetSSRFProtectedHTTPClient()
	if protected == nil {
		return &http.Client{Timeout: balanceMonitorRequestTime}
	}
	if service.ValidateSSRFProtectedFetchURL(baseURL) == nil {
		return protected
	}
	channelBaseURLs, err := model.GetChannelBaseURLs()
	if err != nil {
		common.SysError(common.LogText("balance monitor: failed to load channel base URLs: %s", err.Error()))
		return protected
	}
	host := balanceMonitorHost(baseURL)
	if host != "" && slices.ContainsFunc(channelBaseURLs, func(channelBaseURL string) bool {
		return balanceMonitorHost(channelBaseURL) == host
	}) {
		return service.GetHttpClient()
	}
	return protected
}

func balanceMonitorRequest(ctx context.Context, site *model.BalanceMonitorSite, method, path string, extraHeaders map[string]string) (*balanceMonitorHTTPResponse, error) {
	return balanceMonitorSend(ctx, site, method, path, nil, extraHeaders)
}

// balanceMonitorSend 向上游发请求；body 不为 nil 时作为 JSON 请求体发送。
func balanceMonitorSend(ctx context.Context, site *model.BalanceMonitorSite, method, path string, body []byte, extraHeaders map[string]string) (*balanceMonitorHTTPResponse, error) {
	base := strings.TrimRight(strings.TrimSpace(site.BaseUrl), "/")
	if base == "" {
		return nil, errors.New("缺少上游地址")
	}
	reqCtx, cancel := context.WithTimeout(ctx, balanceMonitorRequestTime)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, base+path, reader)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", balanceMonitorUserAgent)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	if site.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+site.AccessToken)
	}
	if site.Cookie != "" {
		req.Header.Set("Cookie", site.Cookie)
	}
	for key, value := range extraHeaders {
		if value != "" {
			req.Header.Set(key, value)
		}
	}

	resp, err := balanceMonitorHTTPClient(base).Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求上游失败: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, fmt.Errorf("读取上游响应失败: %w", err)
	}
	return &balanceMonitorHTTPResponse{Status: resp.StatusCode, Body: respBody, Headers: resp.Header}, nil
}

// errBalanceMonitorNoTokenEndpoint 表示上游没有所请求的生成访问令牌接口。
var errBalanceMonitorNoTokenEndpoint = errors.New("上游生成访问令牌的接口无法识别")

// balanceMonitorLoginNewAPI 用账号密码登录 New API / One API 上游，再让上游生成
// 系统访问令牌，供之后的采样使用。密码只用于这一次获取，不保存，也不写进日志；
// 登录得到的会话用完即丢。开启了两步验证、Passkey 或人机验证的账号无法这样登录。
//
// v1.0.0-rc.22 前的上游返回 data.id 和会话 Cookie，之后改为返回 data.user 和登录令牌。
// v1.0.0-rc.41 起按权限创建令牌，这里只要查看个人资料（含余额）的权限，且永不过期；
// 更早的上游每个账号只有一个令牌，生成新的之后，之前生成的会失效。
func balanceMonitorLoginNewAPI(ctx context.Context, baseUrl, username, password string) (string, int, error) {
	credentials, err := common.Marshal(map[string]string{"username": username, "password": password})
	if err != nil {
		return "", 0, err
	}
	site := &model.BalanceMonitorSite{BaseUrl: baseUrl}
	resp, err := balanceMonitorSend(ctx, site, http.MethodPost, "/api/user/login", credentials, nil)
	if err != nil {
		return "", 0, err
	}
	var login struct {
		Success bool `json:"success"`
		Data    struct {
			Id                  int    `json:"id"`
			Require2FA          bool   `json:"require_2fa"`
			RequireVerification bool   `json:"require_verification"`
			AccessToken         string `json:"access_token"`
			User                struct {
				Id int `json:"id"`
			} `json:"user"`
		} `json:"data"`
	}
	if err := common.Unmarshal(resp.Body, &login); err != nil {
		return "", 0, fmt.Errorf("上游登录接口返回 HTTP %d，不是 New API / One API 的格式", resp.Status)
	}
	if !login.Success {
		return "", 0, fmt.Errorf("上游登录失败%s", balanceMonitorUpstreamMessage(resp.Body))
	}
	if login.Data.Require2FA || login.Data.RequireVerification {
		return "", 0, errors.New("上游账号开启了两步验证或 Passkey，无法一键获取，请在上游生成访问令牌后粘贴")
	}
	if login.Data.User.Id > 0 && login.Data.AccessToken != "" {
		site.UserId, site.AccessToken = login.Data.User.Id, login.Data.AccessToken
		grant := map[string]any{"scopes": []string{"profile:read"}, "expires_at": 0}
		token, err := balanceMonitorGenerateNewAPIToken(ctx, site, password, http.MethodPost, "/api/user/access_tokens", grant)
		if errors.Is(err, errBalanceMonitorNoTokenEndpoint) {
			token, err = balanceMonitorGenerateNewAPIToken(ctx, site, password, http.MethodGet, "/api/user/token", nil)
		}
		return token, site.UserId, err
	}
	if login.Data.Id <= 0 {
		return "", 0, errors.New("上游登录成功，但没有返回用户 ID")
	}
	cookies := (&http.Response{Header: resp.Headers}).Cookies()
	if len(cookies) == 0 {
		return "", 0, errors.New("上游登录成功，但没有返回会话 Cookie")
	}
	pairs := make([]string, 0, len(cookies))
	for _, cookie := range cookies {
		pairs = append(pairs, cookie.Name+"="+cookie.Value)
	}
	site.UserId, site.Cookie = login.Data.Id, strings.Join(pairs, "; ")
	token, err := balanceMonitorGenerateNewAPIToken(ctx, site, password, http.MethodGet, "/api/user/token", nil)
	return token, site.UserId, err
}

// balanceMonitorGenerateNewAPIToken 让已登录的 New API 上游生成系统访问令牌。v1.0.0-rc.34 起
// 上游会要求先验证身份，这时用登录的密码验证一次再重试。grant 是要授予的权限和过期时间，
// 验证时也要带上同一份；旧接口没有权限可选，传 nil。
func balanceMonitorGenerateNewAPIToken(ctx context.Context, site *model.BalanceMonitorSite, password, method, path string, grant map[string]any) (string, error) {
	verification := map[string]any{"method": "password", "scope": "access_token.generate", "password": password}
	var body []byte
	if grant != nil {
		verification["context"] = grant
		creation := map[string]any{"name": "余额监控"}
		maps.Copy(creation, grant)
		encoded, err := common.Marshal(creation)
		if err != nil {
			return "", err
		}
		body = encoded
	}
	headers := map[string]string{"New-Api-User": strconv.Itoa(site.UserId)}
	resp, err := balanceMonitorSend(ctx, site, method, path, body, headers)
	if err != nil {
		return "", err
	}
	object, err := balanceMonitorDecode(resp.Body)
	if err == nil && object["code"] == "SECURITY_PROOF_REQUIRED" {
		encoded, err := common.Marshal(verification)
		if err != nil {
			return "", err
		}
		verified, err := balanceMonitorSend(ctx, site, http.MethodPost, "/api/verify", encoded, headers)
		if err != nil {
			return "", err
		}
		var result struct {
			Data struct {
				ProofToken string `json:"proof_token"`
			} `json:"data"`
		}
		if common.Unmarshal(verified.Body, &result) != nil || result.Data.ProofToken == "" {
			return "", fmt.Errorf("上游生成访问令牌前要验证身份，密码验证没有通过（HTTP %d%s）", verified.Status, balanceMonitorUpstreamMessage(verified.Body))
		}
		headers["X-Security-Proof"] = result.Data.ProofToken
		resp, err = balanceMonitorSend(ctx, site, method, path, body, headers)
		if err != nil {
			return "", err
		}
		object, err = balanceMonitorDecode(resp.Body)
		if err != nil {
			return "", err
		}
	}
	if _, known := object["success"]; !known {
		return "", fmt.Errorf("%w（%s 返回 HTTP %d）", errBalanceMonitorNoTokenEndpoint, path, resp.Status)
	}
	token, _ := object["data"].(string)
	if created, ok := object["data"].(map[string]any); ok {
		token, _ = created["token"].(string)
	}
	if token == "" {
		return "", fmt.Errorf("上游生成访问令牌失败%s", balanceMonitorUpstreamMessage(resp.Body))
	}
	return token, nil
}

func balanceMonitorDecode(body []byte) (map[string]any, error) {
	if len(body) == 0 {
		return nil, errors.New("上游返回空响应")
	}
	var payload any
	if err := common.Unmarshal(body, &payload); err != nil {
		text := string(body)
		if len(text) > 200 {
			text = text[:200]
		}
		return nil, fmt.Errorf("上游返回的不是 JSON：%s", text)
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return nil, errors.New("上游返回的 JSON 不是对象")
	}
	return object, nil
}

// balanceMonitorUnwrap 取 new-api 风格的 {success, data} 里的 data。
func balanceMonitorUnwrap(object map[string]any) map[string]any {
	if data, ok := object["data"].(map[string]any); ok {
		if inner, ok := data["data"].(map[string]any); ok {
			return inner
		}
		return data
	}
	return object
}

func balanceMonitorNum(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case string:
		s := strings.TrimSpace(v)
		s = strings.TrimPrefix(s, "$")
		s = strings.TrimPrefix(s, "¥")
		s = strings.ReplaceAll(s, ",", "")
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

// balanceMonitorDeepFind 广度优先查找第一个可用的金额字段。
func balanceMonitorDeepFind(value any, keys []string, maxDepth int) (string, float64, bool) {
	return balanceMonitorDeepFindAt(value, keys, maxDepth, 0)
}

func balanceMonitorDeepFindAt(value any, keys []string, maxDepth, depth int) (string, float64, bool) {
	if depth > maxDepth || value == nil {
		return "", 0, false
	}
	switch node := value.(type) {
	case map[string]any:
		for _, key := range keys {
			if raw, exists := node[key]; exists {
				if num, ok := balanceMonitorNum(raw); ok {
					return key, num, true
				}
			}
		}
		for _, child := range node {
			if _, isObject := child.(map[string]any); isObject {
				if key, num, ok := balanceMonitorDeepFindAt(child, keys, maxDepth, depth+1); ok {
					return key, num, true
				}
			}
			if list, isList := child.([]any); isList {
				if key, num, ok := balanceMonitorDeepFindAt(list, keys, maxDepth, depth+1); ok {
					return key, num, true
				}
			}
		}
	case []any:
		for index, child := range node {
			if index >= 20 {
				break
			}
			if key, num, ok := balanceMonitorDeepFindAt(child, keys, maxDepth, depth+1); ok {
				return key, num, true
			}
		}
	}
	return "", 0, false
}

func balanceMonitorFetch(ctx context.Context, site *model.BalanceMonitorSite) (*balanceMonitorFetchResult, error) {
	switch site.Kind {
	case model.BalanceMonitorKindSub2API:
		return balanceMonitorFetchSub2API(ctx, site)
	case model.BalanceMonitorKindNewAPI, model.BalanceMonitorKindOneAPI:
		return balanceMonitorFetchNewAPI(ctx, site)
	default:
		return balanceMonitorFetchGeneric(ctx, site)
	}
}

func balanceMonitorFetchNewAPI(ctx context.Context, site *model.BalanceMonitorSite) (*balanceMonitorFetchResult, error) {
	// 自动发现建的 New API 站点一开始没有凭据，先用绑定渠道的 Key 查。
	if strings.TrimSpace(site.AccessToken) == "" && strings.TrimSpace(site.Cookie) == "" {
		ownErr := &balanceMonitorCredentialError{reason: "还没有凭据"}
		const advice = "请编辑这个上游，用上游账号密码一键获取访问令牌（系统访问令牌不会过期），或在上游为渠道的 Key 开启“允许查询用户额度”"
		return balanceMonitorFetchByChannels(ctx, site, ownErr, advice, balanceMonitorFetchNewAPIUsage)
	}
	extra := map[string]string{}
	if site.UserId > 0 {
		extra["New-Api-User"] = strconv.Itoa(site.UserId)
	}
	resp, err := balanceMonitorRequest(ctx, site, http.MethodGet, "/api/user/self", extra)
	if err != nil {
		return nil, err
	}
	if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
		if site.Cookie == "" {
			return nil, errBalanceMonitorNeedLogin
		}
		token, cookie, refreshErr := balanceMonitorRefreshNewAPI(ctx, site)
		if refreshErr != nil {
			return nil, errBalanceMonitorNeedLogin
		}
		// 刷新可能轮换一次性的 refresh cookie，必须立刻落库，不能等到采样成功。
		if saveErr := model.UpdateBalanceMonitorSiteCredentials(site.Id, token, cookie); saveErr != nil {
			common.SysError(common.LogText("failed to persist refreshed balance monitor credentials for site %d: %s", site.Id, saveErr.Error()))
		}
		site.AccessToken, site.Cookie = token, cookie
		resp, err = balanceMonitorRequest(ctx, site, http.MethodGet, "/api/user/self", extra)
		if err != nil {
			return nil, err
		}
		if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
			return nil, errBalanceMonitorNeedLogin
		}
	}
	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("/api/user/self 返回 HTTP %d", resp.Status)
	}
	object, err := balanceMonitorDecode(resp.Body)
	if err != nil {
		return nil, err
	}
	self := balanceMonitorUnwrap(object)

	quotaPerUnit := balanceMonitorFetchQuotaPerUnit(ctx, site)
	rate := site.CNYFactor(balanceMonitorCNYRate())

	quota, hasQuota := balanceMonitorNum(self["quota"])
	usedQuota, hasUsed := balanceMonitorNum(self["used_quota"])
	if !hasQuota {
		key, value, ok := balanceMonitorDeepFind(self, balanceMonitorMoneyKeys, 6)
		if !ok {
			return nil, errors.New("接口可访问，但没有找到 quota 或余额字段")
		}
		// 没有 quota 时拿到的是金额，单位以站点设置为准。
		if strings.EqualFold(strings.TrimSpace(site.Unit), "usd") {
			value *= rate
		}
		result := &balanceMonitorFetchResult{
			Balance: balanceMonitorRound(value),
			Note:    fmt.Sprintf("字段 %s", key),
		}
		return result, nil
	}

	balanceUSD := quota / quotaPerUnit
	result := &balanceMonitorFetchResult{
		Balance: balanceMonitorRound(balanceUSD * rate),
		Note:    fmt.Sprintf("quota %s ÷ %s × %s", formatBalanceMonitorNumber(quota), formatBalanceMonitorNumber(quotaPerUnit), formatBalanceMonitorNumber(rate)),
	}
	if hasUsed {
		usedCNY := usedQuota / quotaPerUnit * rate
		result.Used = &usedCNY
	}
	return result, nil
}

// balanceMonitorFetchNewAPIUsage 用 API Key 查 /api/usage/token/ 里的账户余额（user_quota）。
// 上游为这个 Key 开启“允许查询用户额度”后才返回 user_quota；total_available 是 Key 自己的
// 剩余额度，不是账户余额，所以不取。
func balanceMonitorFetchNewAPIUsage(ctx context.Context, site *model.BalanceMonitorSite, key string) (*balanceMonitorFetchResult, error) {
	resp, err := balanceMonitorRequest(ctx, &model.BalanceMonitorSite{BaseUrl: site.BaseUrl, AccessToken: key}, http.MethodGet, "/api/usage/token/", nil)
	if err != nil {
		return nil, err
	}
	if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
		return nil, &balanceMonitorCredentialError{reason: fmt.Sprintf("上游拒绝了这个 API Key（HTTP %d%s）", resp.Status, balanceMonitorUpstreamMessage(resp.Body))}
	}
	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("/api/usage/token/ 返回 HTTP %d%s", resp.Status, balanceMonitorUpstreamMessage(resp.Body))
	}
	object, err := balanceMonitorDecode(resp.Body)
	if err != nil {
		return nil, err
	}
	// 查询失败时上游仍返回 HTTP 200，只是没有 data。
	usage, ok := object["data"].(map[string]any)
	if !ok {
		return nil, &balanceMonitorCredentialError{reason: "/api/usage/token/ 没有返回数据" + balanceMonitorUpstreamMessage(resp.Body)}
	}
	userQuota, _ := usage["user_quota"].(map[string]any)
	quota, ok := balanceMonitorNum(userQuota["total_available"])
	if !ok {
		return nil, &balanceMonitorCredentialError{reason: "上游没有为这个 API Key 开启“允许查询用户额度”，/api/usage/token/ 只返回 Key 自己的剩余额度，不是账户余额"}
	}
	quotaPerUnit := balanceMonitorFetchQuotaPerUnit(ctx, &model.BalanceMonitorSite{BaseUrl: site.BaseUrl})
	rate := site.CNYFactor(balanceMonitorCNYRate())
	result := &balanceMonitorFetchResult{
		Balance: balanceMonitorRound(quota / quotaPerUnit * rate),
		Note:    fmt.Sprintf("/api/usage/token/ · user_quota %s ÷ %s × %s", formatBalanceMonitorNumber(quota), formatBalanceMonitorNumber(quotaPerUnit), formatBalanceMonitorNumber(rate)),
	}
	if usedQuota, ok := balanceMonitorNum(userQuota["total_used"]); ok {
		usedCNY := usedQuota / quotaPerUnit * rate
		result.Used = &usedCNY
	}
	return result, nil
}

func balanceMonitorFetchQuotaPerUnit(ctx context.Context, site *model.BalanceMonitorSite) float64 {
	quotaPerUnit := common.QuotaPerUnit
	if quotaPerUnit <= 0 {
		quotaPerUnit = 500000
	}
	resp, err := balanceMonitorRequest(ctx, site, http.MethodGet, "/api/status", nil)
	if err != nil || resp.Status != http.StatusOK {
		return quotaPerUnit
	}
	object, err := balanceMonitorDecode(resp.Body)
	if err != nil {
		return quotaPerUnit
	}
	status := balanceMonitorUnwrap(object)
	for _, key := range []string{"quota_per_unit", "QuotaPerUnit", "quotaPerUnit"} {
		if value, ok := balanceMonitorNum(status[key]); ok && value > 0 {
			return value
		}
	}
	return quotaPerUnit
}

func balanceMonitorRefreshNewAPI(ctx context.Context, site *model.BalanceMonitorSite) (string, string, error) {
	resp, err := balanceMonitorRequest(ctx, site, http.MethodPost, "/api/user/auth/refresh", nil)
	if err != nil {
		return "", "", err
	}
	if resp.Status != http.StatusOK {
		return "", "", fmt.Errorf("/api/user/auth/refresh 返回 HTTP %d", resp.Status)
	}
	object, err := balanceMonitorDecode(resp.Body)
	if err != nil {
		return "", "", err
	}
	body := balanceMonitorUnwrap(object)
	token, _ := body["access_token"].(string)
	if token == "" {
		return "", "", errors.New("刷新凭据未返回 access_token")
	}
	cookie := site.Cookie
	for _, raw := range resp.Headers.Values("Set-Cookie") {
		first := strings.SplitN(raw, ";", 2)[0]
		if strings.HasPrefix(first, "new_api_refresh=") {
			value := strings.TrimPrefix(first, "new_api_refresh=")
			if value != "" {
				cookie = balanceMonitorMergeCookie(cookie, "new_api_refresh", value)
			}
		}
	}
	return token, cookie, nil
}

func balanceMonitorMergeCookie(header, name, value string) string {
	parts := strings.Split(header, ";")
	out := make([]string, 0, len(parts)+1)
	found := false
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.HasPrefix(part, name+"=") {
			out = append(out, name+"="+value)
			found = true
			continue
		}
		out = append(out, part)
	}
	if !found {
		out = append(out, name+"="+value)
	}
	return strings.Join(out, "; ")
}

// balanceMonitorChannelKeyAttempts 是一次采样最多试几个绑定渠道的 Key。Sub2API 按来源 IP
// 统计无效鉴权（默认每分钟 120 次封禁），采样和转发共用本机 IP，所以要控制失败次数。
const balanceMonitorChannelKeyAttempts = 3

// balanceMonitorChannelKeyHints 记住每个上游最近一次查到余额的渠道（站点 ID → 渠道 ID），
// 下次先试它，避免每次都先撞一遍会被拒的 Key。
var balanceMonitorChannelKeyHints sync.Map

// balanceMonitorCredentialError 表示这份凭据本身查不到余额：登录令牌过期、Key 被上游拒绝，
// 或者 Key 有额度上限、/v1/usage 不返回账户余额。遇到它可以改用绑定渠道的 Key 再查；
// 网络错误和上游 5xx 不属于这一类，换 Key 也没用。
type balanceMonitorCredentialError struct {
	reason string
}

func (e *balanceMonitorCredentialError) Error() string { return e.reason }

// balanceMonitorIsSessionToken 判断凭据是不是 Sub2API 的登录令牌（JWT）。API Key 的前缀由上游
// 配置（默认 sk-），不能按前缀认 Key，所以反过来认 JWT：三段、以 eyJ 开头。
func balanceMonitorIsSessionToken(token string) bool {
	return strings.HasPrefix(token, "eyJ") && strings.Count(token, ".") == 2
}

// balanceMonitorSessionTokenExpiry 读出登录令牌 exp 声明里的过期时间（秒），读不出时返回 0。
// 只用来给管理员提示，不校验签名。
func balanceMonitorSessionTokenExpiry(token string) int64 {
	if !balanceMonitorIsSessionToken(token) {
		return 0
	}
	_, rest, _ := strings.Cut(token, ".")
	claimsPart, _, _ := strings.Cut(rest, ".")
	payload, err := base64.RawURLEncoding.DecodeString(claimsPart)
	if err != nil {
		return 0
	}
	var claims struct {
		Exp float64 `json:"exp"`
	}
	if common.Unmarshal(payload, &claims) != nil {
		return 0
	}
	return int64(claims.Exp)
}

// balanceMonitorUpstreamMessage 取上游错误响应里的说明，拼在 HTTP 状态码后面，方便判断被拒的原因。
func balanceMonitorUpstreamMessage(body []byte) string {
	var payload struct {
		Code    any    `json:"code"`
		Message string `json:"message"`
		Error   any    `json:"error"`
	}
	if common.Unmarshal(body, &payload) != nil {
		return ""
	}
	message := payload.Message
	switch detail := payload.Error.(type) {
	case map[string]any:
		if text, ok := detail["message"].(string); ok && text != "" {
			message = text
		}
	case string:
		if message == "" {
			message = detail
		}
	}
	if code, ok := payload.Code.(string); ok && code != "" {
		message = strings.TrimSpace(code + " " + message)
	}
	runes := []rune(strings.TrimSpace(message))
	if len(runes) == 0 {
		return ""
	}
	if len(runes) > 120 {
		runes = runes[:120]
	}
	return "：" + string(runes)
}

// balanceMonitorFetchSub2API 依次用站点自己的凭据和绑定渠道的 API Key 查余额。
// 登录令牌 24 小时左右就过期，而绑定渠道的 Key 本来就要一直可用才能转发，所以凭据失效
// 或没填时改用渠道 Key，余额不会因为令牌过期而断掉。
func balanceMonitorFetchSub2API(ctx context.Context, site *model.BalanceMonitorSite) (*balanceMonitorFetchResult, error) {
	token := strings.TrimSpace(site.AccessToken)
	var ownErr error
	switch {
	case token == "":
		ownErr = &balanceMonitorCredentialError{reason: "没有填写凭据"}
	case balanceMonitorIsSessionToken(token):
		result, err := balanceMonitorFetchSub2APISession(ctx, site)
		if err == nil {
			return result, nil
		}
		ownErr = err
	default:
		result, err := balanceMonitorFetchSub2APIUsage(ctx, site, token)
		if err == nil {
			return result, nil
		}
		ownErr = err
	}
	var credentialErr *balanceMonitorCredentialError
	if !errors.As(ownErr, &credentialErr) {
		return nil, ownErr
	}
	return balanceMonitorFetchByChannels(ctx, site, ownErr, "请在编辑里填一个不限额度、不限 IP 的 API Key", balanceMonitorFetchSub2APIUsage)
}

// balanceMonitorFetchSub2APISession 用登录令牌查 /api/v1/auth/me 里的余额。
// 令牌里的过期时间已过时不再发请求：上游一定会拒绝，还会记一次认证失败。
func balanceMonitorFetchSub2APISession(ctx context.Context, site *model.BalanceMonitorSite) (*balanceMonitorFetchResult, error) {
	if expiry := balanceMonitorSessionTokenExpiry(strings.TrimSpace(site.AccessToken)); expiry > 0 && expiry <= common.GetTimestamp() {
		return nil, &balanceMonitorCredentialError{reason: "登录令牌已过期（Sub2API 登录令牌一般 24 小时过期）"}
	}
	resp, err := balanceMonitorRequest(ctx, site, http.MethodGet, "/api/v1/auth/me", nil)
	if err != nil {
		return nil, err
	}
	if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
		return nil, &balanceMonitorCredentialError{reason: fmt.Sprintf("登录令牌被上游拒绝（HTTP %d%s）", resp.Status, balanceMonitorUpstreamMessage(resp.Body))}
	}
	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("/api/v1/auth/me 返回 HTTP %d%s", resp.Status, balanceMonitorUpstreamMessage(resp.Body))
	}
	object, err := balanceMonitorDecode(resp.Body)
	if err != nil {
		return nil, err
	}
	key, value, ok := balanceMonitorDeepFind(balanceMonitorUnwrap(object), balanceMonitorMoneyKeys, 6)
	if !ok {
		return nil, errors.New("/api/v1/auth/me 可访问，但没有找到余额字段")
	}
	return &balanceMonitorFetchResult{
		Balance: balanceMonitorRound(value * site.CNYFactor(balanceMonitorCNYRate())),
		Note:    fmt.Sprintf("/api/v1/auth/me · 字段 %s", key),
	}, nil
}

// balanceMonitorFetchSub2APIUsage 用 API Key 查 /v1/usage 里的钱包余额（balance 字段）。
// Key 设了额度或速率上限、或属于订阅分组时，/v1/usage 的 remaining 是 Key 或订阅自己的剩余
// 额度，不是账户余额，这时不取 remaining，而是说明原因。
func balanceMonitorFetchSub2APIUsage(ctx context.Context, site *model.BalanceMonitorSite, key string) (*balanceMonitorFetchResult, error) {
	resp, err := balanceMonitorRequest(ctx, &model.BalanceMonitorSite{BaseUrl: site.BaseUrl, AccessToken: key}, http.MethodGet, "/v1/usage", nil)
	if err != nil {
		return nil, err
	}
	if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
		return nil, &balanceMonitorCredentialError{reason: fmt.Sprintf("上游拒绝了这个 API Key（HTTP %d%s）", resp.Status, balanceMonitorUpstreamMessage(resp.Body))}
	}
	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("/v1/usage 返回 HTTP %d%s", resp.Status, balanceMonitorUpstreamMessage(resp.Body))
	}
	usage, err := balanceMonitorDecode(resp.Body)
	if err != nil {
		return nil, err
	}
	if valid, ok := usage["isValid"].(bool); ok && !valid {
		return nil, &balanceMonitorCredentialError{reason: "上游说这个 API Key 无效（isValid=false）"}
	}
	value, ok := balanceMonitorNum(usage["balance"])
	mode, _ := usage["mode"].(string)
	if !ok && mode == "" {
		// 早期版本的 /v1/usage 没有 mode 字段，只用 remaining 返回钱包余额。
		value, ok = balanceMonitorNum(usage["remaining"])
	}
	if !ok {
		planName, _ := usage["planName"].(string)
		switch {
		case mode == "quota_limited":
			return nil, &balanceMonitorCredentialError{reason: "这个 API Key 设了额度或速率上限，/v1/usage 只返回 Key 自己的剩余额度，不是账户余额"}
		case planName != "":
			return nil, &balanceMonitorCredentialError{reason: fmt.Sprintf("这个 API Key 属于订阅分组「%s」，/v1/usage 只返回订阅额度，不是钱包余额", planName)}
		default:
			return nil, &balanceMonitorCredentialError{reason: "/v1/usage 没有返回 balance 字段"}
		}
	}
	return &balanceMonitorFetchResult{
		Balance: balanceMonitorRound(value * site.CNYFactor(balanceMonitorCNYRate())),
		Note:    "/v1/usage · balance",
	}, nil
}

// balanceMonitorFetchByChannels 用绑定到这个上游的渠道 Key 调 fetch 查余额，都查不到时在报错里附上
// advice。只用启用中、且和上游是同一家（见 balanceMonitorUpstreamKey，如 api.socode.cc 与
// www.socode.cc）的渠道，防止把别家上游的 Key 发出去。
func balanceMonitorFetchByChannels(ctx context.Context, site *model.BalanceMonitorSite, ownErr error, advice string, fetch func(context.Context, *model.BalanceMonitorSite, string) (*balanceMonitorFetchResult, error)) (*balanceMonitorFetchResult, error) {
	upstreamKey := balanceMonitorUpstreamKey(site.BaseUrl)
	channelIds := site.GetChannelIds()
	var channels []*model.Channel
	if upstreamKey != "" && len(channelIds) > 0 {
		loaded, err := model.GetChannelsByIds(channelIds)
		if err != nil {
			return nil, fmt.Errorf("%s；读取绑定渠道失败：%w", ownErr.Error(), err)
		}
		channels = loaded
	}
	hintedId := 0
	if hinted, ok := balanceMonitorChannelKeyHints.Load(site.Id); ok {
		hintedId, _ = hinted.(int)
	}
	sort.SliceStable(channels, func(i, j int) bool {
		if (channels[i].Id == hintedId) != (channels[j].Id == hintedId) {
			return channels[i].Id == hintedId
		}
		return channels[i].Id < channels[j].Id
	})

	failures := make([]string, 0, balanceMonitorChannelKeyAttempts)
	triedKeys := make(map[string]struct{}, balanceMonitorChannelKeyAttempts)
	// 站点自己的凭据刚被拒过，渠道里同一个 Key 不再发一遍。
	ownKey := strings.TrimSpace(site.AccessToken)
	for _, channel := range channels {
		if len(triedKeys) >= balanceMonitorChannelKeyAttempts {
			break
		}
		if channel.Status != common.ChannelStatusEnabled {
			continue
		}
		if balanceMonitorUpstreamKey(channel.GetBaseURL()) != upstreamKey {
			continue
		}
		keys := channel.GetKeys()
		if len(keys) == 0 {
			continue
		}
		// 多 Key 渠道只试第一个，每次采样的请求数才有上限。
		key := strings.TrimSpace(keys[0])
		if key == "" || strings.HasPrefix(key, "{") {
			continue
		}
		if _, tried := triedKeys[key]; tried || key == ownKey {
			continue
		}
		triedKeys[key] = struct{}{}
		result, err := fetch(ctx, site, key)
		if err == nil {
			balanceMonitorChannelKeyHints.Store(site.Id, channel.Id)
			result.Note = fmt.Sprintf("渠道 #%d 的 API Key · %s", channel.Id, result.Note)
			return result, nil
		}
		failures = append(failures, fmt.Sprintf("渠道 #%d：%s", channel.Id, err.Error()))
		var credentialErr *balanceMonitorCredentialError
		if !errors.As(err, &credentialErr) {
			// 上游本身出错时换 Key 也没用。
			break
		}
	}
	if len(failures) == 0 {
		return nil, fmt.Errorf("%s；也没有可用的绑定渠道 Key（需要启用中、和上游同一域名的渠道）。%s", ownErr.Error(), advice)
	}
	return nil, fmt.Errorf("%s；绑定渠道的 Key 也查不到余额（%s）。%s", ownErr.Error(), strings.Join(failures, "；"), advice)
}

func balanceMonitorFetchGeneric(ctx context.Context, site *model.BalanceMonitorSite) (*balanceMonitorFetchResult, error) {
	tried := make([]string, 0, len(balanceMonitorGenericPaths))
	unauthorized := 0
	for _, path := range balanceMonitorGenericPaths {
		resp, err := balanceMonitorRequest(ctx, site, http.MethodGet, path, nil)
		if err != nil {
			tried = append(tried, fmt.Sprintf("%s:请求失败", path))
			continue
		}
		tried = append(tried, fmt.Sprintf("%s:%d", path, resp.Status))
		if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
			unauthorized++
			continue
		}
		if resp.Status != http.StatusOK {
			continue
		}
		object, decodeErr := balanceMonitorDecode(resp.Body)
		if decodeErr != nil {
			continue
		}
		payload := balanceMonitorUnwrap(object)
		key, value, ok := balanceMonitorDeepFind(payload, balanceMonitorMoneyKeys, 6)
		if !ok {
			key, value, ok = balanceMonitorDeepFind(object, balanceMonitorMoneyKeys, 6)
		}
		if !ok {
			continue
		}
		return &balanceMonitorFetchResult{
			Balance: balanceMonitorRound(value * site.CNYFactor(balanceMonitorCNYRate())),
			Note:    fmt.Sprintf("%s · 字段 %s", path, key),
		}, nil
	}
	if unauthorized >= len(balanceMonitorGenericPaths) {
		return nil, errBalanceMonitorNeedLogin
	}
	return nil, fmt.Errorf("没有找到可用余额接口（%s）", strings.Join(tried, "，"))
}

func formatBalanceMonitorNumber(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// balanceMonitorSampleSite 采样一个站点并落库；凭据刷新在适配器内即时写回。
func balanceMonitorSampleSite(ctx context.Context, site *model.BalanceMonitorSite) *model.BalanceMonitorSnapshot {
	start := time.Now()
	snapshot := &model.BalanceMonitorSnapshot{
		SiteId: site.Id,
		Ts:     common.GetTimestamp(),
	}
	result, err := balanceMonitorFetch(ctx, site)
	snapshot.LatencyMs = int(time.Since(start).Milliseconds())
	if err != nil {
		snapshot.Ok = false
		snapshot.Error = err.Error()
	} else {
		// 查余额期间管理员可能改了充值价，已有采样已换算成新价格，这一条也要按新价格入库。
		if current, currentErr := model.GetBalanceMonitorSiteById(site.Id); currentErr == nil {
			siteRate := balanceMonitorCNYRate()
			result.Balance *= current.CNYFactor(siteRate) / site.CNYFactor(siteRate)
		}
		snapshot.Ok = true
		snapshot.Balance = balanceMonitorRound(result.Balance)
		snapshot.Currency = "CNY"
	}
	if err := model.InsertBalanceMonitorSnapshot(snapshot); err != nil {
		common.SysError(common.LogText("failed to save balance monitor snapshot for site %d: %s", site.Id, err.Error()))
	}
	if snapshot.Ok {
		balanceMonitorCheckAlert(ctx, site, snapshot.Balance, snapshot.Ts)
	}
	return snapshot
}

type balanceMonitorSampleSummary struct {
	Total     int `json:"total"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Cleaned   int `json:"cleaned"`
	// Added 和 Bound 是这一轮自动发现新建的站点数、补绑的渠道数，只有定时任务会填。
	Added int `json:"added,omitempty"`
	Bound int `json:"bound,omitempty"`
}

// balanceMonitorSampleAll 采样所有启用的站点，并清理过期采样。
func balanceMonitorSampleAll(ctx context.Context) (balanceMonitorSampleSummary, error) {
	summary := balanceMonitorSampleSummary{}
	sites, err := model.GetBalanceMonitorSites()
	if err != nil {
		return summary, err
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, balanceMonitorWorkers)
	for _, site := range sites {
		if !site.Enabled {
			continue
		}
		summary.Total++
		wg.Add(1)
		go func(site *model.BalanceMonitorSite) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			snapshot := balanceMonitorSampleSite(ctx, site)
			mu.Lock()
			if snapshot.Ok {
				summary.Succeeded++
			} else {
				summary.Failed++
			}
			mu.Unlock()
		}(site)
	}
	wg.Wait()

	cutoff := common.GetTimestamp() - balanceMonitorSnapshotTTL
	if cleaned, cleanErr := model.DeleteBalanceMonitorSnapshotsBefore(cutoff); cleanErr == nil {
		summary.Cleaned = int(cleaned)
	} else {
		common.SysError(common.LogText("failed to clean balance monitor snapshots: %s", cleanErr.Error()))
	}
	return summary, nil
}
