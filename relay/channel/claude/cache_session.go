package claude

import (
	"fmt"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Local routing threshold, not a guarantee that the provider cached it.
const minCachedPromptBytes = 1 << 10

// addCacheSession gives an upstream that routes by metadata.user_id a stable
// session for requests sharing a cached prefix. Keep the client's session in
// that field intact; otherwise prefer an explicit session over the prefix.
func addCacheSession(c *gin.Context, request *dto.ClaudeRequest, info *relaycommon.RelayInfo) {
	clientUserID := gjson.GetBytes(request.Metadata, "user_id").String()
	if strings.Contains(clientUserID, "_session_") || gjson.Get(clientUserID, "session_id").String() != "" {
		return
	}

	sticky := info.GetChannelID() == aggregatedClaudeChannelID
	system, _ := request.System.([]any)
	if text, ok := request.System.(string); sticky && ok && text != "" {
		system = []any{map[string]any{"type": "text", "text": text}}
	}
	prompt := slices.Concat(request.GetTools(), system)
	if len(request.Messages) > 0 {
		// A breakpoint on the last block of a message moves on with the
		// conversation, and the id must not change with it.
		content, _ := request.Messages[0].Content.([]any)
		if (!sticky || len(request.Messages) == 1) && len(content) != 0 {
			content = content[:len(content)-1]
		}
		prompt = append(prompt, content...)
	}
	// Existing channels use the last breakpoint. Keep their session IDs
	// stable while the aggregator uses the first reusable breakpoint.
	var cached []byte
	for i := range prompt {
		if !sticky {
			i = len(prompt) - 1 - i
		}
		item := prompt[i]
		block, _ := item.(map[string]any)
		if block["cache_control"] == nil {
			continue
		}
		prefix, err := common.Marshal(prompt[:i+1])
		if err != nil {
			return
		}
		if len(prefix) >= minCachedPromptBytes {
			cached = prefix
			break
		}
		if !sticky {
			return
		}
	}
	if cached == nil {
		return
	}

	if sticky {
		explicit := gjson.GetBytes(request.Metadata, "session_id").String()
		if c != nil && c.Request != nil {
			explicit = requestSession(c, request)
		}
		if explicit != "" {
			// Separate explicit IDs from serialized prompt arrays.
			cached = []byte("session\n" + explicit)
		}
	}

	// Hashed with the gateway's secret, so that the upstream cannot tell which
	// user or text an id stands for.
	hash := common.GenerateHMAC(fmt.Sprintf("claude cache session\n%d\n%s\n%q\n%s", info.UserId, request.Model, clientUserID, cached))
	session := fmt.Sprintf(`{"session_id":"%s"}`, uuid.NewSHA1(uuid.Nil, []byte(hash)))
	// This fails for an array, which is left for the upstream to reject.
	if metadata, err := sjson.SetBytes(request.Metadata, "user_id", session); err == nil {
		request.Metadata = metadata
	}
}
