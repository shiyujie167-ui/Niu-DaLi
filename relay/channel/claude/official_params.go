package claude

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/reasoning"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// The Claude API's messages for thinking types a model does not have.
const (
	unsupportedThinkingType   = `"thinking.type.%s" is not supported for this model. Use "thinking.type.adaptive" and "output_config.effort" to control thinking behavior.`
	thinkingOffIsBetweenTools = `To turn thinking off on this model, send "thinking": {"type": "between_tools"} instead of {"type": "disabled"}. The model does not think before responding. The short updates it writes between tool calls come back as thinking blocks.`
)

const (
	messageEffortBeta = "mid-conversation-output-config-2026-07-01"
	taskBudgetBeta    = "task-budgets-2026-03-13"
	minTaskBudget     = 20000
)

// messageEfforts are the levels a message's output_config.effort takes.
var messageEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// officialParamRejection returns the message with which the Claude API
// answers a 400 when the request sets thinking or sampling the model does not
// accept, a computer use tool without a valid screen size, an invalid
// per-message effort or too small a task budget, and "" when it accepts them.
// betas is the anthropic-beta list the upstream gets. Some upstreams take these
// requests anyway, and tools that compare a channel with the official API count
// that against the channel. Models the gateway does not know accept everything.
func officialParamRejection(model string, request *dto.ClaudeRequest, betas []string) string {
	if tools, ok := request.Tools.(json.RawMessage); ok && reasoning.IsKnownClaudeModel(model) {
		for i, tool := range gjson.ParseBytes(tools).Array() {
			toolType := tool.Get("type").String()
			if toolType != computerToolType && toolType != "computer_20250124" {
				continue
			}
			for _, field := range []string{"display_width_px", "display_height_px"} {
				size := tool.Get(field)
				if size.Type == gjson.Null {
					return fmt.Sprintf("tools.%d.%s.%s: Field required", i, toolType, field)
				}
				// The API also rejects 1024.0 and "1024", so the JSON text is read.
				if pixels, err := strconv.ParseUint(size.Raw, 10, 64); err != nil || pixels == 0 {
					return fmt.Sprintf("tools.%d.%s.%s: Input should be a positive integer greater than 0", i, toolType, field)
				}
			}
		}
	}
	if reasoning.IsKnownClaudeModel(model) {
		for i, message := range request.Messages {
			if len(message.OutputConfig) == 0 {
				continue
			}
			if !slices.Contains(betas, messageEffortBeta) {
				return fmt.Sprintf("messages.%d.output_config: Extra inputs are not permitted", i)
			}
			effort := gjson.GetBytes(message.OutputConfig, "effort")
			if effort.Exists() && (effort.Type != gjson.String || !slices.Contains(messageEfforts, effort.Str)) {
				return fmt.Sprintf("messages.%d.output_config.effort: Input should be 'low', 'medium', 'high', 'xhigh' or 'max'", i)
			}
		}
		total := gjson.GetBytes(request.OutputConfig, "task_budget.total")
		if slices.Contains(betas, taskBudgetBeta) && total.Type == gjson.Number && total.Num < minTaskBudget {
			return fmt.Sprintf("output_config.task_budget.total: Input should be greater than or equal to %d", minTaskBudget)
		}
	}
	if request.Thinking != nil {
		switch request.Thinking.Type {
		case "enabled":
			if !reasoning.ClaudeAcceptsThinkingBudget(model) {
				return fmt.Sprintf(unsupportedThinkingType, "enabled")
			}
		case "disabled":
			switch reasoning.ClaudeThinkingOffType(model) {
			case "between_tools":
				return thinkingOffIsBetweenTools
			case "":
				return fmt.Sprintf(unsupportedThinkingType, "disabled")
			}
		}
	}
	// These models keep only the default sampling: temperature 1, top_p of
	// at least 0.99, and no top_k.
	if !reasoning.ClaudeRequiresStrictSampling(model) {
		return ""
	}
	switch {
	case request.Temperature != nil && *request.Temperature != 1:
		return "`temperature` is deprecated for this model."
	case request.TopP != nil && *request.TopP < 0.99:
		return "`top_p` is deprecated for this model."
	case request.TopK != nil:
		return "`top_k` is deprecated for this model."
	}
	return ""
}

// promoteUnannouncedEffort is promoteMessageEffort for a request that has not
// been sent yet, and reports whether it changed the request. It leaves one with
// any per-message setting other than a valid effort as it is, for the caller to
// reject.
func promoteUnannouncedEffort(request *dto.ClaudeRequest) bool {
	messages := make([]dto.ClaudeMessage, 0, len(request.Messages))
	last := ""
	for _, message := range request.Messages {
		if len(message.OutputConfig) == 0 {
			messages = append(messages, message)
			continue
		}
		config := gjson.ParseBytes(message.OutputConfig)
		effort := config.Get("effort")
		if len(config.Map()) != 1 || effort.Type != gjson.String || !slices.Contains(messageEfforts, effort.Str) {
			return false
		}
		last = effort.Str
		// A system message without content is there only for its effort.
		blocks, isBlocks := message.Content.([]any)
		if message.Role == "system" && (message.Content == nil || message.Content == "" || (isBlocks && len(blocks) == 0)) {
			continue
		}
		message.OutputConfig = nil
		messages = append(messages, message)
	}
	if last == "" {
		return false
	}
	outputConfig, err := sjson.SetBytes(request.OutputConfig, "effort", last)
	if err != nil {
		return false
	}
	request.Messages = messages
	request.OutputConfig = outputConfig
	return true
}
