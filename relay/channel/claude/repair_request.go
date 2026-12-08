package claude

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/gin-gonic/gin"
)

// The repairs below fix client mistakes for which Claude rejects the whole
// request with a 400. They replace the values they change instead of editing
// them, because those can be shared with the client request that a retry
// converts again.

var invalidToolUseIDChars = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// repairClaudeSystem keeps what Claude accepts in system: text blocks that are
// not blank. A block of another type becomes a text block if it carries text,
// and is dropped otherwise.
func repairClaudeSystem(c *gin.Context, request *dto.ClaudeRequest) {
	blocks, ok := request.System.([]any)
	if !ok {
		return
	}
	repaired := make([]any, 0, len(blocks))
	for _, item := range blocks {
		block, ok := item.(map[string]any)
		if !ok {
			return
		}
		text, _ := block["text"].(string)
		blank := strings.TrimSpace(text) == ""
		if block["type"] != dto.ContentTypeText {
			// Log the type only, because the rest is the client's prompt.
			logger.LogWarn(c, common.LogText("Claude request has a system block of type %v (blank: %t)", block["type"], blank))
			textBlock := map[string]any{"type": dto.ContentTypeText, "text": text}
			if cacheControl, ok := block["cache_control"]; ok {
				textBlock["cache_control"] = cacheControl
			}
			block = textBlock
		}
		if !blank {
			repaired = append(repaired, block)
		}
	}
	if len(repaired) == 0 {
		request.System = nil
		return
	}
	request.System = repaired
}

// repairClaudeToolUseIDs renames tool_use ids that are empty, have characters
// Claude does not allow, or repeat within a message, together with the tool_result
// blocks that answer them.
func repairClaudeToolUseIDs(request *dto.ClaudeRequest) {
	// upstreamIDs maps a client id to the ids sent for it, in order, for the
	// tool_use blocks of the latest assistant message.
	var upstreamIDs map[string][]string
	for i, message := range request.Messages {
		blocks, ok := message.Content.([]any)
		if !ok {
			continue
		}
		used := make(map[string]bool)
		if message.Role == "assistant" {
			upstreamIDs = make(map[string][]string)
		}
		copied := false
		for j, item := range blocks {
			block, _ := item.(map[string]any)
			field, newID := "", ""
			switch {
			case block["type"] == "tool_use" && message.Role == "assistant":
				field = "id"
				id, _ := block[field].(string)
				base := cmp.Or(invalidToolUseIDChars.ReplaceAllString(id, "_"), "_")
				newID = base
				for n := 2; used[newID]; n++ {
					newID = fmt.Sprintf("%s_%d", base, n)
				}
				used[newID] = true
				upstreamIDs[id] = append(upstreamIDs[id], newID)
			case block["type"] == "tool_result":
				field = "tool_use_id"
				id, _ := block[field].(string)
				ids := upstreamIDs[id]
				if len(ids) == 0 {
					continue
				}
				newID = ids[0]
				if len(ids) > 1 {
					upstreamIDs[id] = ids[1:]
				}
			default:
				continue
			}
			if block[field] == newID {
				continue
			}
			if !copied {
				blocks = slices.Clone(blocks)
				request.Messages[i].Content = blocks
				copied = true
			}
			block = maps.Clone(block)
			block[field] = newID
			blocks[j] = block
		}
	}
}
