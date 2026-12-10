package controller

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

// 飞书机器人设置保存在配置项里。键名以 Token / Secret 结尾，系统设置的配置项
// 列表会隐藏它们的值。
const (
	balanceMonitorFeishuWebhookOption = "BalanceMonitorFeishuWebhookToken"
	balanceMonitorFeishuSecretOption  = "BalanceMonitorFeishuSignSecret"
	// 余额一直低于阈值时，每隔这么久再提醒一次。
	balanceMonitorAlertRepeatSeconds = 6 * 60 * 60
)

func balanceMonitorFeishuSettings() (webhook, secret string) {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	return common.OptionMap[balanceMonitorFeishuWebhookOption], common.OptionMap[balanceMonitorFeishuSecretOption]
}

// balanceMonitorSendFeishu 通过飞书自定义机器人发送一条文本消息。设置了签名
// 密钥时按飞书的签名校验规则附带 timestamp 和 sign。
func balanceMonitorSendFeishu(ctx context.Context, webhook, secret, text string) error {
	if webhook == "" {
		return errors.New("还没有设置飞书机器人 Webhook 地址")
	}
	payload := map[string]any{
		"msg_type": "text",
		"content":  map[string]string{"text": text},
	}
	if secret != "" {
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(timestamp+"\n"+secret))
		payload["timestamp"] = timestamp
		payload["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	body, err := common.Marshal(payload)
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, webhook, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("构造飞书请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := service.GetSSRFProtectedHTTPClient()
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("请求飞书失败: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var result struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := common.Unmarshal(respBody, &result); err != nil {
		return fmt.Errorf("飞书返回 HTTP %d，无法识别", resp.StatusCode)
	}
	if result.Code != 0 {
		return fmt.Errorf("飞书拒绝了消息：%d %s", result.Code, result.Msg)
	}
	return nil
}

// balanceMonitorCheckAlert 在每次采样成功后判断余额是否低于阈值。余额刚跌破
// 阈值时立即报警，一直低于阈值时每 6 小时提醒一次，回到阈值以上时发恢复通知。
// 发送失败不记录报警状态，下次采样会再试。
func balanceMonitorCheckAlert(ctx context.Context, site *model.BalanceMonitorSite, balance float64, now int64) {
	if site.AlertThreshold <= 0 {
		return
	}
	webhook, secret := balanceMonitorFeishuSettings()
	if webhook == "" {
		return
	}
	var text string
	var alertedAt int64
	switch {
	case balance < site.AlertThreshold:
		if site.AlertedAt > 0 && now-site.AlertedAt < balanceMonitorAlertRepeatSeconds {
			return
		}
		text = fmt.Sprintf("【余额报警】上游「%s」余额 ¥%.2f，低于报警阈值 ¥%.2f，请及时充值。", site.Name, balance, site.AlertThreshold)
		alertedAt = now
	case site.AlertedAt > 0:
		text = fmt.Sprintf("【余额恢复】上游「%s」余额 ¥%.2f，已回到报警阈值 ¥%.2f 以上。", site.Name, balance, site.AlertThreshold)
	default:
		return
	}
	text += "\n时间：" + time.Unix(now, 0).In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05")
	if err := balanceMonitorSendFeishu(ctx, webhook, secret, text); err != nil {
		common.SysError(common.LogText("failed to send balance alert for site %d: %s", site.Id, err.Error()))
		return
	}
	site.AlertedAt = alertedAt
	if err := model.UpdateBalanceMonitorSiteAlertedAt(site.Id, alertedAt); err != nil {
		common.SysError(common.LogText("failed to save balance alert state for site %d: %s", site.Id, err.Error()))
	}
}

func balanceMonitorAlertSettingsView() gin.H {
	webhook, secret := balanceMonitorFeishuSettings()
	masked := ""
	if webhook != "" {
		masked = webhook
		if len(webhook) > 12 {
			masked = webhook[:strings.LastIndex(webhook, "/")+1] + "****" + webhook[len(webhook)-4:]
		}
	}
	return gin.H{"webhook_set": webhook != "", "webhook_masked": masked, "secret_set": secret != ""}
}

func GetBalanceMonitorAlertSettings(c *gin.Context) {
	common.ApiSuccess(c, balanceMonitorAlertSettingsView())
}

type balanceMonitorAlertSettingsRequest struct {
	// Webhook 和 Secret 留空表示保持原值；Clear 为 true 时两者一起清空。
	Webhook string `json:"webhook"`
	Secret  string `json:"secret"`
	Clear   bool   `json:"clear"`
}

func UpdateBalanceMonitorAlertSettings(c *gin.Context) {
	var req balanceMonitorAlertSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorMsg(c, "请求体格式不正确")
		return
	}
	values := map[string]string{}
	if req.Clear {
		values[balanceMonitorFeishuWebhookOption] = ""
		values[balanceMonitorFeishuSecretOption] = ""
	}
	if webhook := strings.TrimSpace(req.Webhook); webhook != "" {
		parsed, err := url.Parse(webhook)
		if err != nil || parsed.Scheme != "https" ||
			(parsed.Host != "open.feishu.cn" && parsed.Host != "open.larksuite.com") ||
			!strings.HasPrefix(parsed.Path, "/open-apis/bot/v2/hook/") {
			common.ApiErrorMsg(c, "请填写飞书自定义机器人的 Webhook 地址（https://open.feishu.cn/open-apis/bot/v2/hook/...）")
			return
		}
		values[balanceMonitorFeishuWebhookOption] = webhook
	}
	if secret := strings.TrimSpace(req.Secret); secret != "" {
		values[balanceMonitorFeishuSecretOption] = secret
	}
	if len(values) > 0 {
		if err := model.UpdateOptionsBulk(values); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	recordManageAudit(c, "balance_monitor.alert_settings.update", map[string]any{"clear": req.Clear, "webhook_changed": req.Webhook != "", "secret_changed": req.Secret != ""})
	common.ApiSuccess(c, balanceMonitorAlertSettingsView())
}

func TestBalanceMonitorAlert(c *gin.Context) {
	webhook, secret := balanceMonitorFeishuSettings()
	text := "【余额报警测试】这是一条测试消息，收到说明余额报警已接通。"
	if err := balanceMonitorSendFeishu(c.Request.Context(), webhook, secret, text); err != nil {
		common.ApiErrorMsg(c, err.Error())
		return
	}
	common.ApiSuccess(c, nil)
}
