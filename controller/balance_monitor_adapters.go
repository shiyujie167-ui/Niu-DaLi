package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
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
//   - sub2api：GET /api/v1/auth/me（登录用户）或 GET /v1/usage（渠道 Key）
//   - newapi / oneapi：GET /api/user/self（凭据过期时用 cookie 刷新一次）
//   - generic：依次探测常见用户信息接口并深度查找余额字段
//
// 所有余额最终都换算成人民币，与站内计费规则保持一致：
// new-api 系为 quota ÷ quota_per_unit × 汇率。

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

func balanceMonitorToCNY(value float64, unit string) float64 {
	if strings.EqualFold(strings.TrimSpace(unit), "usd") {
		return value * balanceMonitorCNYRate()
	}
	return value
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

	client := service.GetSSRFProtectedHTTPClient()
	if client == nil {
		client = &http.Client{Timeout: balanceMonitorRequestTime}
	}
	resp, err := client.Do(req)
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

// balanceMonitorLoginNewAPI 用账号密码登录 New API / One API 上游，再让上游生成
// 系统访问令牌，供之后的采样使用。密码只用于这一次登录，不保存，也不写进日志；
// 登录得到的会话 Cookie 用完即丢。上游生成新令牌后，这个账号之前生成的系统访问
// 令牌会失效。开启了两步验证或人机验证的账号无法这样登录。
func balanceMonitorLoginNewAPI(ctx context.Context, baseUrl, username, password string) (string, int, error) {
	upstreamMessage := func(message string) string {
		runes := []rune(strings.TrimSpace(message))
		if len(runes) > 200 {
			runes = runes[:200]
		}
		return string(runes)
	}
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
		Success bool   `json:"success"`
		Message string `json:"message"`
		Data    struct {
			Id         int  `json:"id"`
			Require2FA bool `json:"require_2fa"`
		} `json:"data"`
	}
	if err := common.Unmarshal(resp.Body, &login); err != nil {
		return "", 0, fmt.Errorf("上游登录接口返回 HTTP %d，不是 New API / One API 的格式", resp.Status)
	}
	if !login.Success {
		return "", 0, fmt.Errorf("上游登录失败：%s", upstreamMessage(login.Message))
	}
	if login.Data.Require2FA {
		return "", 0, errors.New("上游账号开启了两步验证，无法一键获取，请在上游生成访问令牌后粘贴")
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
	site.Cookie = strings.Join(pairs, "; ")
	resp, err = balanceMonitorSend(ctx, site, http.MethodGet, "/api/user/token", nil, map[string]string{"New-Api-User": strconv.Itoa(login.Data.Id)})
	if err != nil {
		return "", 0, err
	}
	var generated struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
		Data    string `json:"data"`
	}
	if err := common.Unmarshal(resp.Body, &generated); err != nil {
		return "", 0, fmt.Errorf("上游生成访问令牌的接口返回 HTTP %d，无法识别", resp.Status)
	}
	if !generated.Success || generated.Data == "" {
		return "", 0, fmt.Errorf("上游生成访问令牌失败：%s", upstreamMessage(generated.Message))
	}
	return generated.Data, login.Data.Id, nil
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
	rate := balanceMonitorCNYRate()

	quota, hasQuota := balanceMonitorNum(self["quota"])
	usedQuota, hasUsed := balanceMonitorNum(self["used_quota"])
	if !hasQuota {
		key, value, ok := balanceMonitorDeepFind(self, balanceMonitorMoneyKeys, 6)
		if !ok {
			return nil, errors.New("接口可访问，但没有找到 quota 或余额字段")
		}
		result := &balanceMonitorFetchResult{
			Balance: balanceMonitorRound(balanceMonitorToCNY(value, site.Unit)),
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

// errBalanceMonitorSub2APISessionExpired 说明登录令牌（会话 JWT）过期：Sub2API 不提供续期，改填 API Key 才能长期采样。
var errBalanceMonitorSub2APISessionExpired = errors.New("登录令牌已过期（Sub2API 登录令牌有效期一般 1–24 小时），请改填上游的 API Key（sk-…），Key 不会过期")

func balanceMonitorFetchSub2API(ctx context.Context, site *model.BalanceMonitorSite) (*balanceMonitorFetchResult, error) {
	// API Key 只能查 /v1/usage；登录令牌（JWT）才去 /api/v1/auth/me。
	if strings.HasPrefix(strings.TrimSpace(site.AccessToken), "sk-") {
		return balanceMonitorFetchSub2APIUsage(ctx, site, 0)
	}
	resp, err := balanceMonitorRequest(ctx, site, http.MethodGet, "/api/v1/auth/me", nil)
	if err != nil {
		return nil, err
	}
	if resp.Status == http.StatusOK {
		object, decodeErr := balanceMonitorDecode(resp.Body)
		if decodeErr == nil {
			payload := balanceMonitorUnwrap(object)
			if key, value, ok := balanceMonitorDeepFind(payload, balanceMonitorMoneyKeys, 6); ok {
				return &balanceMonitorFetchResult{
					Balance: balanceMonitorRound(balanceMonitorToCNY(value, site.Unit)),
					Note:    fmt.Sprintf("/api/v1/auth/me · 字段 %s", key),
				}, nil
			}
			if key, value, ok := balanceMonitorDeepFind(object, balanceMonitorMoneyKeys, 6); ok {
				return &balanceMonitorFetchResult{
					Balance: balanceMonitorRound(balanceMonitorToCNY(value, site.Unit)),
					Note:    fmt.Sprintf("/api/v1/auth/me · 字段 %s", key),
				}, nil
			}
		}
	}
	if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
		return nil, errBalanceMonitorSub2APISessionExpired
	}
	return balanceMonitorFetchSub2APIUsage(ctx, site, resp.Status)
}

// balanceMonitorFetchSub2APIUsage 用 API Key 查 /v1/usage；authMeStatus 为 0 表示没有先试 /api/v1/auth/me。
func balanceMonitorFetchSub2APIUsage(ctx context.Context, site *model.BalanceMonitorSite, authMeStatus int) (*balanceMonitorFetchResult, error) {
	usageResp, usageErr := balanceMonitorRequest(ctx, site, http.MethodGet, "/v1/usage", nil)
	if usageErr != nil {
		return nil, usageErr
	}
	if usageResp.Status == http.StatusUnauthorized || usageResp.Status == http.StatusForbidden {
		return nil, errBalanceMonitorNeedLogin
	}
	if usageResp.Status != http.StatusOK {
		if authMeStatus == 0 {
			return nil, fmt.Errorf("/v1/usage 不可用（HTTP %d）", usageResp.Status)
		}
		return nil, fmt.Errorf("/api/v1/auth/me 与 /v1/usage 均不可用（HTTP %d / %d）", authMeStatus, usageResp.Status)
	}
	usage, decodeErr := balanceMonitorDecode(usageResp.Body)
	if decodeErr != nil {
		return nil, decodeErr
	}
	if valid, ok := usage["isValid"].(bool); ok && !valid {
		return nil, errors.New("Sub2API Key 无效（isValid=false）")
	}
	value, hasValue := balanceMonitorNum(usage["remaining"])
	if !hasValue {
		value, hasValue = balanceMonitorNum(usage["balance"])
	}
	if !hasValue {
		return nil, errors.New("/v1/usage 没有返回余额字段")
	}
	return &balanceMonitorFetchResult{
		Balance: balanceMonitorRound(balanceMonitorToCNY(value, site.Unit)),
		Note:    "/v1/usage · remaining",
	}, nil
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
			Balance: balanceMonitorRound(balanceMonitorToCNY(value, site.Unit)),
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
