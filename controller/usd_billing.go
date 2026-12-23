package controller

import (
	"errors"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
)

var usdReceipt = regexp.MustCompile(`^[A-Za-z0-9._-]{6,64}$`)
var usdAmount = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})(\.[0-9]{1,2})?$`)

func formatUSD(units int64) string {
	return decimal.NewFromInt(units).Div(decimal.NewFromInt(relaycommon.USDQuotaPerUnit)).String()
}

// userWithUSD is a user as administrators see one, with the USD wallet next to
// the original one.
type userWithUSD struct {
	*model.User
	USDBilling bool   `json:"usd_billing,omitempty"`
	USDBalance string `json:"usd_balance,omitempty"`
	USDUsed    string `json:"usd_used,omitempty"`
}

func withUSDWallets(users []*model.User) ([]userWithUSD, error) {
	ids := make([]int, 0, len(users))
	for _, user := range users {
		ids = append(ids, user.Id)
	}
	wallets, err := model.USDWallets(ids)
	if err != nil {
		return nil, err
	}
	items := make([]userWithUSD, 0, len(users))
	for _, user := range users {
		item := userWithUSD{User: user}
		if wallet, ok := wallets[user.Id]; ok {
			item.USDBilling = true
			item.USDBalance = formatUSD(wallet.Balance)
			item.USDUsed = formatUSD(wallet.Spent)
		}
		items = append(items, item)
	}
	return items, nil
}

func usdError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, model.ErrUSDInvalid):
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid USD billing parameters"))
	case errors.Is(err, model.ErrUSDInsufficient):
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Credit USD before switching."))
	case errors.Is(err, model.ErrUSDConflict):
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("USD account changed or receipt already used"))
	default:
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("USD billing unavailable"))
	}
}

// Do not let an enrolled customer open a legacy payment or redeem an
// old-currency voucher into an account that cannot spend that balance.
// Existing callbacks still close their original orders in the old ledger.
func RequireLegacyWallet(c *gin.Context) {
	account, err := service.USDAccountForUser(c.GetInt("id"))
	if err != nil || account != nil {
		c.Abort()
		if err != nil {
			usdError(c, err)
			return
		}
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Invalid operation"))
		return
	}
	c.Next()
}

// Never accept a target user from a self-service request body. The only
// writes are session-only root actions, not a user-controlled payment callback.
func usdTarget(c *gin.Context) (*model.User, bool) {
	id := c.GetInt("id")
	if c.Param("id") != "" {
		if c.GetInt("role") != common.RoleRootUser {
			c.AbortWithStatus(http.StatusForbidden)
			return nil, false
		}
		id, _ = strconv.Atoi(c.Param("id"))
	} else if c.Request.Method != http.MethodGet {
		c.AbortWithStatus(http.StatusForbidden)
		return nil, false
	}
	if id <= 0 {
		usdError(c, model.ErrUSDInvalid)
		return nil, false
	}
	user, err := model.GetUserById(id, false)
	if err != nil || user == nil || user.Status != common.UserStatusEnabled || user.Role != common.RoleCommonUser {
		usdError(c, model.ErrUSDInvalid)
		return nil, false
	}
	return user, true
}

func GetUSDBilling(c *gin.Context) {
	user, ok := usdTarget(c)
	if !ok {
		return
	}
	offset, err := strconv.Atoi(c.DefaultQuery("offset", "0"))
	limit, limitErr := strconv.Atoi(c.DefaultQuery("limit", "30"))
	kind := c.Query("kind")
	if err != nil || limitErr != nil || offset < 0 || limit < 1 || limit > 100 || (kind != "" && kind != "credit") {
		usdError(c, model.ErrUSDInvalid)
		return
	}
	account, err := service.USDAccountForUser(user.Id)
	if err != nil {
		usdError(c, err)
		return
	}
	// A draft is for the operator only. The customer still uses the original
	// wallet and must not see rates or credits that are not in use.
	prepared := false
	if account == nil && c.Param("id") != "" {
		draft, err := model.GetUSDDraft(user.Id)
		if err != nil {
			usdError(c, err)
			return
		}
		if draft != nil {
			account, prepared = &draft.USDAccount, true
		}
	}
	if !service.USDBillingEnabled() && account == nil {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	pv, models := service.USDCatalogInfo()
	groups := service.GetUserUsableGroups(user.Group)
	delete(groups, "auto")
	data := gin.H{"enabled": account != nil && !prepared, "version": 0, "balance": "0", "currency": "USD", "rates": map[string]int{}, "entries": []gin.H{}, "has_more": false,
		"groups": slices.Sorted(maps.Keys(groups)), "price_version": pv, "models": models}
	if prepared {
		data["prepared"] = true
	}
	if account != nil {
		data["balance"] = formatUSD(account.Balance)
		data["held"] = formatUSD(account.Held)
		if c.Param("id") != "" && c.Query("open_reservations") == "true" {
			// Only a rollback check needs this, and it reads every entry of the
			// customer.
			open, err := model.USDOpenReservations(user.Id)
			if err != nil {
				usdError(c, err)
				return
			}
			data["open_reservations"] = open
		}
		data["catalog_matches"] = account.PriceVersion == pv && pv != ""
		if account.PriceVersion != pv || pv == "" {
			data["models"] = []string{}
		}
		data["rates"] = account.Rates
		data["version"] = account.Version
		history, err := model.ListUSDEntries(user.Id, kind, offset, limit+1)
		if err != nil {
			usdError(c, err)
			return
		}
		data["has_more"] = len(history) > limit
		entries := make([]gin.H, 0, min(len(history), limit))
		for _, row := range history[:min(len(history), limit)] {
			entries = append(entries, gin.H{"id": row.ID, "kind": row.Kind, "reference": row.Reference,
				"group": row.Group, "model": row.Model, "version": row.Version, "price_version": row.PriceVersion, "list_usd": row.ListUSD, "rate_bps": row.RateBPS,
				"created_at": row.CreatedAt, "amount": formatUSD(row.Amount), "balance": formatUSD(row.Balance), "delta": formatUSD(row.Delta)})
		}
		data["entries"] = entries
	}
	common.ApiSuccess(c, data)
}

func decodeUSDRequest(c *gin.Context, body any, fields ...string) error {
	data, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10))
	if err != nil {
		return model.ErrUSDInvalid
	}
	return service.DecodeUSDObject(data, body, fields...)
}

type usdRates struct {
	Version *int           `json:"version"`
	Rates   map[string]int `json:"rates"`
}

func usdRatesRequest(c *gin.Context) (*model.User, usdRates, bool) {
	var body usdRates
	user, ok := usdTarget(c)
	if !ok {
		return nil, body, false
	}
	if !service.USDBillingEnabled() {
		c.AbortWithStatus(http.StatusNotFound)
		return nil, body, false
	}
	if decodeUSDRequest(c, &body, "rates", "version") != nil || body.Version == nil || body.Rates == nil {
		usdError(c, model.ErrUSDInvalid)
		return nil, body, false
	}
	for group := range body.Rates {
		if !service.IsUserSelectableGroup(user.Group, group) {
			usdError(c, model.ErrUSDInvalid)
			return nil, body, false
		}
	}
	return user, body, true
}

// PrepareUSDBilling saves rates for a customer who keeps paying from the
// original wallet until ActivateUSDBilling.
func PrepareUSDBilling(c *gin.Context) {
	user, body, ok := usdRatesRequest(c)
	if !ok {
		return
	}
	pv, _ := service.USDCatalogInfo()
	if err := model.PrepareUSDAccount(user.Id, *body.Version, body.Rates, pv); err != nil {
		usdError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}

func ActivateUSDBilling(c *gin.Context) {
	user, ok := usdTarget(c)
	if !ok {
		return
	}
	if !service.USDBillingEnabled() {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	var body struct {
		Version int `json:"version"`
	}
	if decodeUSDRequest(c, &body, "version") != nil {
		usdError(c, model.ErrUSDInvalid)
		return
	}
	pv, _ := service.USDCatalogInfo()
	if err := model.ActivateUSDAccount(user.Id, body.Version, pv); err != nil {
		usdError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}

func SetUSDBilling(c *gin.Context) {
	user, body, ok := usdRatesRequest(c)
	if !ok {
		return
	}
	pv, _ := service.USDCatalogInfo()
	if err := model.SetUSDRates(user.Id, *body.Version, body.Rates, pv); err != nil {
		usdError(c, err)
		return
	}
	// The DB freeze is authoritative. A cache failure must be visible,
	// never reported as a successful drain, and must not undo the freeze.
	if len(body.Rates) == 0 {
		if model.PrepareUSDRollback(user.Id) != nil {
			common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("USD billing unavailable"), gin.H{"paused": true, "cache_verified": false})
			return
		}
	}
	common.ApiSuccess(c, nil)
}

func CreditUSDBilling(c *gin.Context) {
	user, ok := usdTarget(c)
	if !ok {
		return
	}
	if !service.USDBillingEnabled() {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	var body struct {
		Amount  string `json:"amount"`
		Receipt string `json:"receipt"`
	}
	if decodeUSDRequest(c, &body, "amount", "receipt") != nil || !usdAmount.MatchString(body.Amount) || !usdReceipt.MatchString(body.Receipt) {
		usdError(c, model.ErrUSDInvalid)
		return
	}
	u, err := decimal.NewFromString(body.Amount)
	if err != nil || !u.IsPositive() || u.GreaterThan(decimal.NewFromInt(1_000_000)) {
		usdError(c, model.ErrUSDInvalid)
		return
	}
	// Credit confirmed U at face value. No display rate or top-up bonus.
	units, err := common.WalletQuotaFromDecimalStrict(u.Mul(decimal.NewFromInt(relaycommon.USDQuotaPerUnit)))
	if err != nil {
		usdError(c, model.ErrUSDInvalid)
		return
	}
	if err = model.CreditUSD(user.Id, int64(units), body.Receipt); err != nil {
		usdError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}
