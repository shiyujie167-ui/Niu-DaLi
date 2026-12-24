package claude

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const thinkingBindingBeta = "thinking-binding-controls-2026-08-01"

// On this route an Opus 5.5 block issued without the binding beta is not
// reliably readable with it. Request compatible signatures from the first
// adaptive turn. Never change a client-supplied binding mode.
//
// The beta changes the signature structure and the response fields that the
// upstream returns, so the channel must turn this on.
func canStartBinding(c *gin.Context, info *relaycommon.RelayInfo, request *dto.ClaudeRequest) bool {
	if c == nil || c.Request == nil || info.GetChannelID() != aggregatedClaudeChannelID ||
		info.ChannelType != constant.ChannelTypeAnthropic || info.RelayFormat != types.RelayFormatClaude ||
		info.OriginModelName != "claude-opus-5-5" || info.UpstreamModelName != info.OriginModelName ||
		info.IsModelMapped || info.ReasoningConversion != nil || request.Model != info.UpstreamModelName {
		return false
	}
	if request.Thinking == nil || request.Thinking.Type != "adaptive" || usesThinkingBinding(c, request) ||
		!info.ChannelOtherSettings.ClaudeAutoBinding ||
		!info.ChannelOtherSettings.ClaudeSignatureCheck || info.ChannelSetting.PassThroughBodyEnabled ||
		info.ChannelOtherSettings.ClaudeRequestRepair || info.ChannelOtherSettings.ClaudeSignatureRepair ||
		info.ChannelOtherSettings.ClaudeForeignSignatureRepair ||
		model_setting.GetGlobalSettings().PassThroughRequestEnabled || info.ChannelSetting.SystemPrompt != "" ||
		len(info.HeadersOverride) != 0 || len(info.RequestPluginHeaders) != 0 || len(info.RequestPluginSteps) != 0 ||
		len(request.ContextManagement) != 0 || len(request.Compaction) != 0 || len(request.McpServers) != 0 {
		return false
	}
	// Only a stream flag override (used by this channel) leaves binding inputs intact.
	if len(info.ParamOverride) != 0 {
		ops, ok := info.ParamOverride["operations"].([]any)
		if len(info.ParamOverride) != 1 || !ok {
			return false
		}
		for _, op := range ops {
			set, _ := op.(map[string]any)
			if set["mode"] != "set" || set["path"] != "stream" {
				return false
			}
		}
	}
	for _, item := range request.GetTools() {
		if tool, ok := item.(map[string]any); ok && (tool["defer_loading"] == true ||
			(info.ChannelOtherSettings.ClaudeComputerFallback && tool["type"] == computerToolType)) {
			return false
		}
	}
	return true
}

func bindingHeader(req *http.Request) bool {
	if req == nil {
		return false
	}
	for _, line := range req.Header.Values("anthropic-beta") {
		for value := range strings.SplitSeq(line, ",") {
			if strings.TrimSpace(value) == thinkingBindingBeta {
				return true
			}
		}
	}
	return false
}

func usesThinkingBinding(c *gin.Context, request *dto.ClaudeRequest) bool {
	return (c != nil && bindingHeader(c.Request)) ||
		(request != nil && request.Thinking != nil && len(request.Thinking.BlockBinding) != 0)
}

// A retry may change headers or the request may already have been converted.
// Check the original and outgoing values before editing any signed input.
func protectsThinkingPrefix(c *gin.Context, resp *http.Response, body []byte) bool {
	return (c != nil && bindingHeader(c.Request)) || bindingHeader(resp.Request) ||
		gjson.GetBytes(body, "thinking.block_binding").Exists()
}

// This is a local check for complete turns previously seen on this channel.
// It is not a replacement for the provider's verification of the signature.
type thinkingBinding struct {
	Scope  string `json:"scope"`
	Prefix string `json:"prefix"`
	// Absent on old records: do not switch unverified history to another route.
	Beta bool `json:"beta,omitempty"`
}

func bindingScope(info *relaycommon.RelayInfo) string {
	if info.GetChannelID() != aggregatedClaudeChannelID || info.RelayFormat != types.RelayFormatClaude {
		return ""
	}
	return common.GenerateHMAC(fmt.Sprintf("claude binding v1\n%d\n%d", info.UserId, info.ChannelId))
}

// Equivalent string and text-block forms compare equally. Ignore cache
// markers on blocks, but not fields of the same name inside user tool input.
func prefixBlocks(content any) []any {
	if text, ok := content.(string); ok {
		return []any{map[string]any{"type": "text", "text": text}}
	}
	blocks, _ := content.([]any)
	var out []any
	for _, item := range blocks {
		block, _ := item.(map[string]any)
		if block["type"] == "thinking" || block["type"] == "redacted_thinking" {
			continue
		}
		if _, exists := block["cache_control"]; exists {
			block = maps.Clone(block)
			delete(block, "cache_control")
			item = block
		}
		out = append(out, item)
	}
	return out
}

// Hash incrementally so that checking a long replay never serializes every
// prefix separately. No prompt, tool definition or message text is cached.
// Defer cases requiring provider-side compaction/tool resolution to it.
func thinkingPrefixes(request *dto.ClaudeRequest) []string {
	if len(request.ContextManagement) != 0 || len(request.McpServers) != 0 {
		return nil
	}
	// Match the session check: only exclude the changing billing marker,
	// not the remainder of the system prompt or the conversation.
	system := slices.DeleteFunc(prefixBlocks(request.System), func(item any) bool {
		block, _ := item.(map[string]any)
		text, _ := block["text"].(string)
		return block["type"] == "text" && strings.HasPrefix(text, "x-anthropic-billing-header:")
	})
	if len(system) == 0 {
		system = nil
	}
	tools := request.GetTools()
	for _, item := range tools {
		if tool, ok := item.(map[string]any); ok && tool["defer_loading"] == true {
			return nil
		}
	}
	base, err := common.Marshal([]any{system, prefixBlocks(tools)})
	if err != nil {
		return nil
	}
	hashes := make([]string, len(request.Messages)+1)
	hashes[0] = common.GenerateHMAC("claude prefix v1\n" + string(base))
	for i, message := range request.Messages {
		blocks := prefixBlocks(message.Content)
		for _, item := range blocks {
			if block, ok := item.(map[string]any); ok && block["type"] == "compaction" {
				return nil
			}
		}
		raw, err := common.Marshal([]any{message.Role, blocks})
		if err != nil {
			return nil
		}
		hashes[i+1] = common.GenerateHMAC(hashes[i] + "\n" + string(raw))
	}
	return hashes
}

func issuedPrefix(info *relaycommon.RelayInfo, beta bool) *thinkingBinding {
	scope := bindingScope(info)
	request, ok := info.Request.(*dto.ClaudeRequest)
	if scope == "" || !ok || request == nil || len(request.Messages) == 0 {
		return nil
	}
	hashes := thinkingPrefixes(request)
	if len(hashes) == 0 {
		return nil
	}
	return &thinkingBinding{Scope: scope, Prefix: hashes[len(hashes)-1], Beta: beta}
}
