package helper

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Check the wire format before DTO defaults, unknown-field loss and billing.
// Signed content blocks remain opaque and are left to the issuing endpoint.
func checkStrictClaudeRequest(c *gin.Context, settings dto.ChannelOtherSettings) error {
	reject := func(message string) error {
		common.SetContextKey(c, constant.ContextKeyPublicRequestValidationError, true)
		return types.WithClaudeError(types.ClaudeError{Type: "invalid_request_error", Message: message}, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	if strings.TrimSpace(c.GetHeader("anthropic-version")) == "" {
		return reject("anthropic-version: header is required")
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return err
	}
	body, err := storage.Bytes()
	if err != nil {
		return err
	}
	if !gjson.ValidBytes(body) {
		return reject("Invalid JSON")
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return reject("Input should be a valid object")
	}
	seen := make(map[string]bool)
	var problem string
	root.ForEach(func(key, value gjson.Result) bool {
		k := key.String()
		if seen[k] {
			problem = "Duplicate request field"
			return false
		}
		seen[k] = true
		switch k {
		case "model", "system", "messages", "cache_control", "max_tokens", "stop_sequences",
			"temperature", "top_p", "top_k", "stream", "tools", "safeguards",
			"context_management", "compaction", "output_config", "output_format", "container",
			"tool_choice", "thinking", "mcp_servers", "metadata":
		case "service_tier", "speed", "inference_geo":
			if (k == "speed" && !settings.AllowSpeed) || (k == "service_tier" && !settings.AllowServiceTier) ||
				(k == "inference_geo" && !settings.AllowInferenceGeo) {
				problem = k + ": not enabled for this channel"
			}
		default:
			// Reflect only bounded, ordinary parameter names in a public error.
			if k == "" || len(k) > 64 || strings.Trim(k, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") != "" {
				k = "request"
			}
			problem = k + ": Extra inputs are not permitted"
		}
		return problem == ""
	})
	if problem != "" {
		return reject(problem)
	}
	if !root.Get("messages").IsArray() {
		return reject("messages: Input should be a valid list")
	}
	model := root.Get("model").String()
	if model == "" || model != common.GetContextKeyString(c, constant.ContextKeyOriginalModel) {
		return reject("model: invalid selection")
	}
	if c.Request.URL.Path == "/v1/messages/count_tokens" {
		return nil
	}
	max := root.Get("max_tokens")
	if !max.Exists() {
		return reject("max_tokens: Field required")
	}
	n, err := strconv.ParseInt(max.Raw, 10, 64)
	if err != nil {
		return reject("max_tokens: Input should be a valid integer")
	}
	if n < 1 {
		return reject("max_tokens: Input should be greater than or equal to 1")
	}
	if model == "claude-opus-5" || strings.HasPrefix(model, "claude-opus-5-") || strings.HasPrefix(model, "claude-opus-5.") {
		for _, k := range []string{"temperature", "top_p", "top_k"} {
			if seen[k] {
				return reject(fmt.Sprintf("`%s` is deprecated for this model.", k))
			}
		}
	}
	return nil
}
