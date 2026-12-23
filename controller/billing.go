package controller

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

// Existing dashboard endpoints expose either account totals or token-limited
// totals. Do not include pre-enrollment usage, or reveal the full account to
// callers restricted to one token. OpenAI usage is expressed in cents.
func answerUSDBilling(c *gin.Context, usage bool) bool {
	id := c.GetInt("id")
	account, err := service.USDAccountForUser(id)
	if err != nil {
		usdError(c, err)
		return true
	}
	if account == nil {
		return false
	}
	var limit, spent, expires int64
	if common.DisplayTokenStatEnabled {
		t, e := model.GetTokenById(c.GetInt("token_id"))
		if e != nil || t == nil || t.UserId != id {
			usdError(c, model.ErrUSDInvalid)
			return true
		}
		expires = max(t.ExpiredTime, 0)
		var byToken map[int]int64
		byToken, err = model.USDUsageByToken(id, []int{t.Id})
		spent = byToken[t.Id]
		limit = spent + int64(t.RemainQuota)
		if t.UnlimitedQuota {
			limit = 100000000 * relaycommon.USDQuotaPerUnit
		}
	} else {
		limit, spent, err = model.USDAccountTotals(id)
	}
	if err != nil {
		usdError(c, err)
		return true
	}
	if usage {
		c.JSON(200, OpenAIUsageResponse{Object: "list", TotalUsage: float64(spent) * 100 / relaycommon.USDQuotaPerUnit})
	} else {
		amount := float64(limit) / relaycommon.USDQuotaPerUnit
		c.JSON(200, OpenAISubscriptionResponse{Object: "billing_subscription", HasPaymentMethod: true, SoftLimitUSD: amount, HardLimitUSD: amount, SystemHardLimitUSD: amount, AccessUntil: expires})
	}
	return true
}

func GetSubscription(c *gin.Context) {
	if answerUSDBilling(c, false) {
		return
	}
	var remainQuota int
	var usedQuota int
	var err error
	var token *model.Token
	var expiredTime int64
	if common.DisplayTokenStatEnabled {
		tokenId := c.GetInt("token_id")
		token, err = model.GetTokenById(tokenId)
		expiredTime = token.ExpiredTime
		remainQuota = token.RemainQuota
		usedQuota = token.UsedQuota
	} else {
		userId := c.GetInt("id")
		remainQuota, err = model.GetUserQuota(userId, false)
		usedQuota, err = model.GetUserUsedQuota(userId)
	}
	if expiredTime <= 0 {
		expiredTime = 0
	}
	if err != nil {
		openAIError := types.OpenAIError{
			Message: err.Error(),
			Type:    "upstream_error",
		}
		c.JSON(200, gin.H{
			"error": openAIError,
		})
		return
	}
	quota := remainQuota + usedQuota
	amount := float64(quota)
	// OpenAI 兼容接口中的 *_USD 字段含义保持“额度单位”对应值：
	// 我们将其解释为以“站点展示类型”为准：
	// - USD: 直接除以 QuotaPerUnit
	// - CNY: 先转 USD 再乘汇率
	// - TOKENS: 直接使用 tokens 数量
	switch operation_setting.GetQuotaDisplayType() {
	case operation_setting.QuotaDisplayTypeCNY:
		amount = amount / common.QuotaPerUnit * operation_setting.USDExchangeRate
	case operation_setting.QuotaDisplayTypeTokens:
		// amount 保持 tokens 数值
	default:
		amount = amount / common.QuotaPerUnit
	}
	if token != nil && token.UnlimitedQuota {
		amount = 100000000
	}
	subscription := OpenAISubscriptionResponse{
		Object:             "billing_subscription",
		HasPaymentMethod:   true,
		SoftLimitUSD:       amount,
		HardLimitUSD:       amount,
		SystemHardLimitUSD: amount,
		AccessUntil:        expiredTime,
	}
	c.JSON(200, subscription)
	return
}

func GetUsage(c *gin.Context) {
	if answerUSDBilling(c, true) {
		return
	}
	var quota int
	var err error
	var token *model.Token
	if common.DisplayTokenStatEnabled {
		tokenId := c.GetInt("token_id")
		token, err = model.GetTokenById(tokenId)
		quota = token.UsedQuota
	} else {
		userId := c.GetInt("id")
		quota, err = model.GetUserUsedQuota(userId)
	}
	if err != nil {
		openAIError := types.OpenAIError{
			Message: err.Error(),
			Type:    "new_api_error",
		}
		c.JSON(200, gin.H{
			"error": openAIError,
		})
		return
	}
	amount := float64(quota)
	switch operation_setting.GetQuotaDisplayType() {
	case operation_setting.QuotaDisplayTypeCNY:
		amount = amount / common.QuotaPerUnit * operation_setting.USDExchangeRate
	case operation_setting.QuotaDisplayTypeTokens:
		// tokens 保持原值
	default:
		amount = amount / common.QuotaPerUnit
	}
	usage := OpenAIUsageResponse{
		Object:     "list",
		TotalUsage: amount * 100,
	}
	c.JSON(200, usage)
	return
}
