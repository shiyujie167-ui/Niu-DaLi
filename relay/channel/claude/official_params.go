package claude

import (
	"fmt"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/reasoning"
)

// The Claude API's messages for thinking types a model does not have.
const (
	unsupportedThinkingType   = `"thinking.type.%s" is not supported for this model. Use "thinking.type.adaptive" and "output_config.effort" to control thinking behavior.`
	thinkingOffIsBetweenTools = `To turn thinking off on this model, send "thinking": {"type": "between_tools"} instead of {"type": "disabled"}. The model does not think before responding. The short updates it writes between tool calls come back as thinking blocks.`
)

// officialParamRejection returns the message with which the Claude API
// answers a 400 when the request sets thinking or sampling the model does not
// accept, and "" when it accepts them. Some upstreams take these requests
// anyway, and tools that compare a channel with the official API count that
// against the channel. Models the gateway does not know accept everything.
func officialParamRejection(model string, request *dto.ClaudeRequest) string {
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
