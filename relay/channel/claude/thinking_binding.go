package claude

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const thinkingBindingBeta = "thinking-binding-controls-2026-08-01"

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

func issuedPrefix(info *relaycommon.RelayInfo) *thinkingBinding {
	scope := bindingScope(info)
	request, ok := info.Request.(*dto.ClaudeRequest)
	if scope == "" || !ok || request == nil || len(request.Messages) == 0 {
		return nil
	}
	hashes := thinkingPrefixes(request)
	if len(hashes) == 0 {
		return nil
	}
	return &thinkingBinding{Scope: scope, Prefix: hashes[len(hashes)-1]}
}
