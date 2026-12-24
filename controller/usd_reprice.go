package controller

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
)

// The six decimal places write every wallet unit exactly.
var usdDifference = regexp.MustCompile(`^-?[0-9]{1,10}(\.[0-9]{1,6})?$`)

func usdRepriceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, model.ErrUSDRepriceChanged):
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("The charges or rates changed. Preview again."))
	case errors.Is(err, model.ErrUSDInsufficient):
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("The USD balance does not cover the difference."))
	case errors.Is(err, model.ErrUSDRepriceUnavailable):
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Past charges cannot be recalculated while logs are stored in ClickHouse."))
	default:
		usdError(c, err)
	}
}

func ListUSDReprices(c *gin.Context) {
	user, ok := usdTarget(c)
	if !ok {
		return
	}
	jobs, err := model.ListUSDReprices(user.Id, 5)
	if err != nil {
		usdError(c, err)
		return
	}
	rows := make([]gin.H, 0, len(jobs))
	for _, job := range jobs {
		rows = append(rows, gin.H{"id": job.ID, "status": job.Status, "created_at": job.CreatedAt, "since": job.Since, "until": job.Until,
			"entries": job.Entries, "rewritten": job.Rewritten, "charged": formatUSD(job.Charged), "corrected": formatUSD(job.Corrected),
			"difference": formatUSD(job.Corrected - job.Charged)})
	}
	common.ApiSuccess(c, rows)
}

func PreviewUSDReprice(c *gin.Context) {
	user, ok := usdTarget(c)
	if !ok {
		return
	}
	since, err := strconv.ParseInt(c.DefaultQuery("since", "0"), 10, 64)
	until, untilErr := strconv.ParseInt(c.DefaultQuery("until", "0"), 10, 64)
	if err != nil || untilErr != nil {
		usdError(c, model.ErrUSDInvalid)
		return
	}
	plan, err := model.PlanUSDReprice(user.Id, since, until)
	if err != nil {
		usdRepriceError(c, err)
		return
	}
	groups := make([]gin.H, 0, len(plan.Groups))
	for _, group := range plan.Groups {
		groups = append(groups, gin.H{"group": group.Group, "old_rate_bps": group.OldRate, "new_rate_bps": group.NewRate, "entries": group.Entries,
			"charged": formatUSD(group.Charged), "corrected": formatUSD(group.Corrected), "difference": formatUSD(group.Corrected - group.Charged)})
	}
	common.ApiSuccess(c, gin.H{"since": since, "until": plan.Until, "version": plan.Version, "entries": plan.Entries, "skipped": plan.Skipped,
		"charged": formatUSD(plan.Charged), "corrected": formatUSD(plan.Corrected), "difference": formatUSD(plan.Corrected - plan.Charged), "groups": groups})
}

// StartUSDReprice moves exactly the difference the operator saw in the preview.
func StartUSDReprice(c *gin.Context) {
	user, ok := usdTarget(c)
	if !ok {
		return
	}
	var body struct {
		Since      int64  `json:"since"`
		Until      int64  `json:"until"`
		Version    int    `json:"version"`
		Entries    int    `json:"entries"`
		Difference string `json:"difference"`
	}
	if decodeUSDRequest(c, &body, "since", "until", "version", "entries", "difference") != nil {
		usdError(c, model.ErrUSDInvalid)
		return
	}
	difference, err := decimal.NewFromString(body.Difference)
	if err != nil || !usdDifference.MatchString(body.Difference) {
		usdError(c, model.ErrUSDInvalid)
		return
	}
	units, err := common.WalletQuotaFromDecimalStrict(difference.Mul(decimal.NewFromInt(relaycommon.USDQuotaPerUnit)))
	if err != nil {
		usdError(c, model.ErrUSDInvalid)
		return
	}
	job, err := model.StartUSDReprice(user.Id, c.GetInt("id"), body.Since, body.Until, body.Version, body.Entries, int64(units))
	if err != nil {
		usdRepriceError(c, err)
		return
	}
	service.RunUSDReprice(job.ID)
	common.ApiSuccess(c, gin.H{"id": job.ID})
}

func RestoreUSDReprice(c *gin.Context) {
	user, ok := usdTarget(c)
	if !ok {
		return
	}
	id, err := strconv.Atoi(c.Param("reprice_id"))
	if err != nil {
		usdError(c, model.ErrUSDInvalid)
		return
	}
	if err := model.RestoreUSDReprice(user.Id, id); err != nil {
		usdRepriceError(c, err)
		return
	}
	service.RunUSDReprice(id)
	common.ApiSuccess(c, nil)
}
