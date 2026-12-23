package service

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/gin-gonic/gin"
)

// Only a separately reviewed list-price catalog can enable USD enrollment.
// Never derive it from retail/converted prices or from the display rate.
type usdCatalog struct {
	Status      string            `json:"status"`
	Currency    string            `json:"currency"`
	Version     string            `json:"version"`
	Models      map[string]string `json:"models"`
	Expires     map[string]string `json:"expires,omitempty"`
	cutoff      map[string]int64
	hasAccounts atomic.Bool
}

var activeUSD atomic.Pointer[usdCatalog]

// Scope an embedded instance (including database integration tests) without
// leaking one database's catalog to a subsequently started instance.
func PreserveUSDBilling() func() {
	saved := activeUSD.Load()
	return func() { activeUSD.Store(saved) }
}

// Financial input must not accept two amounts, duplicate model names or
// duplicate group rates (including JSON-escaped equivalents). The schemas
// only allow named scalar fields and one level of maps.
func DecodeUSDObject(data []byte, dst any, fields ...string) error {
	if common.Unmarshal(data, dst) != nil {
		return model.ErrUSDInvalid
	}
	obj := ojson.ParseBytes(data)
	if !obj.IsObject() {
		return model.ErrUSDInvalid
	}
	seen := make(map[string]bool)
	valid := true
	obj.ForEach(func(k, v ojson.Result) bool {
		field := k.String()
		if seen[field] || !slices.Contains(fields, field) {
			valid = false
			return false
		}
		seen[field] = true
		if v.IsObject() {
			sub := make(map[string]bool)
			v.ForEach(func(k, v ojson.Result) bool {
				key := k.String()
				if sub[key] || v.IsObject() || v.IsArray() {
					valid = false
					return false
				}
				sub[key] = true
				return true
			})
		}
		return valid
	})
	if !valid {
		return model.ErrUSDInvalid
	}
	return nil
}

func parseUSDCatalog(data []byte) (*usdCatalog, error) {
	var book usdCatalog
	if len(data) > 2<<20 || DecodeUSDObject(data, &book, "status", "version", "currency", "models", "expires") != nil || book.Status != "approved" || book.Currency != "USD" || strings.TrimSpace(book.Version) == "" || len(book.Version) > 80 || len(book.Models) == 0 || len(book.Models) > 4096 {
		return nil, errors.New("invalid USD price catalog")
	}
	book.cutoff = make(map[string]int64, len(book.Expires))
	for name, raw := range book.Expires {
		until, err := time.Parse(time.RFC3339, raw)
		if err != nil || book.Models[name] == "" || until.Unix() <= 0 {
			return nil, errors.New("invalid USD price expiration")
		}
		book.cutoff[name] = until.Unix()
	}
	for name, expr := range book.Models {
		if name == "" || len(name) > 256 || name != strings.TrimSpace(name) || strings.ContainsAny(name, "*\x00") {
			return nil, errors.New("invalid USD billing model")
		}
		if expr == "builtin" {
			expr, _ = billing_setting.GetBuiltinBillingExpr(name)
			book.Models[name] = expr
		}
		if expr == "" || billing_setting.SmokeTestExpr(expr) != nil || billingexpr.UsedVarsByHash(expr, billingexpr.ExprHashString(expr))["u"] {
			return nil, fmt.Errorf("missing or invalid USD price for %q", name)
		}
	}
	// Include a content fingerprint so a reused human label cannot silently
	// make different tariffs appear to be the same in a customer's journal.
	var material strings.Builder
	for _, m := range slices.Sorted(maps.Keys(book.Models)) {
		fmt.Fprintf(&material, "%q:%q:%d;", m, book.Models[m], book.cutoff[m])
	}
	book.Version += "-" + billingexpr.ExprHashString(material.String())[:12]
	return &book, nil
}

// Gate each new request, not just server startup. Work already accepted
// keeps its original quote even if a list price expires mid-stream.
func (b *usdCatalog) currentModels(now int64) map[string]string {
	if b == nil {
		return nil
	}
	var filtered map[string]string
	for name, ts := range b.cutoff {
		if now >= ts {
			if filtered == nil {
				filtered = maps.Clone(b.Models)
			}
			delete(filtered, name)
		}
	}
	if filtered != nil {
		return filtered
	}
	return b.Models
}

// InitUSDBilling runs once after migration. Even if the file was removed,
// existing USD users remain isolated and cannot fall through to legacy quota.
func InitUSDBilling(path string) error {
	if path == "" {
		var n int64
		if err := model.DB.Model(&model.USDAccount{}).Count(&n).Error; err != nil {
			return err
		}
		// A standby may predate the first enrollment on another node.
		// The startup count is a UI hint, never a funding decision.
		book := &usdCatalog{}
		book.hasAccounts.Store(n != 0)
		activeUSD.Store(book)
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (2<<20)+1))
	if err != nil {
		return err
	}
	book, err := parseUSDCatalog(data)
	if err != nil {
		return err
	}
	activeUSD.Store(book)
	return nil
}

func USDBillingReadOnly() bool {
	book := activeUSD.Load()
	return book != nil && (book.hasAccounts.Load() || len(book.Models) > 0) && len(book.currentModels(common.GetTimestamp())) == 0
}

func USDBillingEnabled() bool {
	book := activeUSD.Load()
	return book != nil && len(book.currentModels(common.GetTimestamp())) > 0
}

func USDCatalogInfo() (string, []string) {
	if book := activeUSD.Load(); book != nil {
		return book.Version, slices.Sorted(maps.Keys(book.currentModels(common.GetTimestamp())))
	}
	return "", nil
}

func USDAccountForUser(id int) (*model.USDAccount, error) {
	book := activeUSD.Load()
	if id <= 0 || book == nil {
		return nil, nil
	}
	a, err := model.GetUSDAccount(id)
	if err == nil && a != nil && !book.hasAccounts.Load() {
		book.hasAccounts.Store(true)
	}
	return a, err
}

const usdAccountKey = "billing.usd_account"

func requestUSDAccount(c *gin.Context, id int) (*model.USDAccount, error) {
	if v, ok := c.Get(usdAccountKey); ok {
		if a, ok := v.(*model.USDAccount); ok && a != nil && a.UserID == id {
			return a, nil
		}
	}
	a, err := USDAccountForUser(id)
	if a != nil && err == nil {
		c.Set(usdAccountKey, a)
	}
	return a, err
}

func allowUSDPath(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost {
		return false
	}
	switch r.URL.Path {
	case "/v1/chat/completions", "/v1/completions", "/v1/messages", "/v1/messages/count_tokens", "/v1/responses", "/v1/embeddings", "/pg/chat/completions":
		return true
	}
	path := r.URL.Path
	return (strings.HasPrefix(path, "/v1beta/models/") || strings.HasPrefix(path, "/v1/models/")) &&
		(strings.HasSuffix(path, ":generateContent") || strings.HasSuffix(path, ":streamGenerateContent"))
}

// Requests outside the synchronous settlement flow must not reach a
// different funding source, including an existing subscription.
func CheckUSDRoute(c *gin.Context, id int) error {
	if activeUSD.Load() == nil {
		return nil
	}
	a, err := requestUSDAccount(c, id)
	if err != nil {
		return errors.New("Unable to verify billing account")
	}
	if a == nil {
		return nil
	}
	book := activeUSD.Load()
	if book == nil || len(book.currentModels(common.GetTimestamp())) == 0 || a.PriceVersion == "" || a.PriceVersion != book.Version || len(a.Rates) == 0 {
		return errors.New("USD billing is paused")
	}
	if !allowUSDPath(c.Request) {
		return errors.New("This endpoint is not available for USD billing")
	}
	return nil
}

func PrepareUSDProfile(c *gin.Context, info *relaycommon.RelayInfo) error {
	book := activeUSD.Load()
	if book == nil || info.USD != nil {
		return nil
	}
	if err := CheckUSDRoute(c, info.UserId); err != nil {
		return err
	}
	v, _ := c.Get(usdAccountKey)
	a, _ := v.(*model.USDAccount)
	if a != nil && a.UserID == info.UserId {
		if a.PriceVersion != book.Version || len(book.Models) == 0 {
			return errors.New("USD price catalog mismatch")
		}
		if !info.IsPlayground && !model.USDTokenActive(a.UserID, info.TokenId, info.TokenKey) {
			return errors.New("USD billing requires an active token")
		}
		info.USD = &relaycommon.USDPricing{Version: a.Version, Rates: a.Rates, PriceVersion: book.Version, Expressions: book.currentModels(common.GetTimestamp())}
	}
	return nil
}

// The first USD book covers synchronous, standard-tier prices only. Check
// both the client's JSON and the final body after plugins/channel overrides.
// Inspect every occurrence so duplicate keys cannot change the upstream mode.
func ValidateUSDOptions(data []byte) error {
	obj := ojson.ParseBytes(data)
	if !obj.IsObject() {
		return errors.New("Expected a JSON object for USD billing")
	}
	var err error
	obj.ForEach(func(key, val ojson.Result) bool {
		switch strings.ToLower(key.String()) {
		case "background":
			if val.Type != ojson.False && val.Type != ojson.Null {
				err = errors.New("Background requests are not available for USD billing")
			}
		case "service_tier", "servicetier":
			switch strings.ToLower(val.String()) {
			case "", "auto", "default", "standard":
			default:
				err = errors.New("Only standard service is priced in USD")
			}
		case "speed":
			if v := strings.ToLower(val.String()); v != "" && v != "standard" && v != "normal" {
				err = errors.New("Only standard processing speed is priced in USD")
			}
		case "inference_geo":
			if v := strings.ToLower(val.String()); v != "" && v != "global" {
				err = errors.New("Only global inference is priced in USD")
			}
		}
		return err == nil
	})
	return err
}

func ValidateUSDStorage(storage common.BodyStorage) error {
	if storage == nil {
		return errors.New("Cannot verify USD request pricing")
	}
	data, err := storage.Bytes()
	if err != nil {
		return errors.New("Cannot verify USD request pricing")
	}
	return ValidateUSDOptions(data)
}

// formatChargeQuota writes a charge in the currency the request is paid in.
func formatChargeQuota(info *relaycommon.RelayInfo, quota int) string {
	if info.USD == nil {
		return logger.FormatQuota(quota)
	}
	return fmt.Sprintf("$%.6f", float64(quota)/relaycommon.USDQuotaPerUnit)
}

// A legacy consumption log is also aggregated as site-currency turnover.
// Keep the protocol/usage trace, but do not mix USD into those amounts.
// Only the transactional settlement journal is authoritative for money.
func legacyLogQuota(info *relaycommon.RelayInfo, other *model.LogOther, quota int) int {
	if info.USD == nil {
		return quota
	}
	other.SetPublic("billing_currency", "USD")
	other.SetPublic("usd_rate_bps", info.USD.RateBPS)
	other.SetPublic("usd_price_version", info.USD.PriceVersion)
	other.SetPublic("usd_calculated_units", quota)
	return 0
}
