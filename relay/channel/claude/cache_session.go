package claude

import (
	"fmt"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// No Claude model caches a prompt this short.
const minCachedPromptBytes = 1 << 10

// addCacheSession gives a request that caches the start of its prompt a session
// id, unless the client sent one. An upstream that spreads requests over several
// accounts sends those of a session to the same one. Without it, the first user
// message may choose the account, and asking something else about the same
// cached prompt misses the cache.
//
// The id stands for the cached prompt, so requests that share the prompt share
// the id, but not across gateway users, models or the client's own user ids.
func addCacheSession(request *dto.ClaudeRequest, gatewayUserID int) {
	clientUserID := gjson.GetBytes(request.Metadata, "user_id").String()
	if strings.Contains(clientUserID, "_session_") || gjson.Get(clientUserID, "session_id").String() != "" {
		return
	}

	system, _ := request.System.([]any)
	prompt := slices.Concat(request.GetTools(), system)
	if len(request.Messages) > 0 {
		// A breakpoint on the last block of a message moves on with the
		// conversation, and the id must not change with it.
		if content, _ := request.Messages[0].Content.([]any); len(content) > 1 {
			prompt = append(prompt, content[:len(content)-1]...)
		}
	}
	for len(prompt) > 0 {
		last, _ := prompt[len(prompt)-1].(map[string]any)
		if last["cache_control"] != nil {
			break
		}
		prompt = prompt[:len(prompt)-1]
	}
	cached, err := common.Marshal(prompt)
	if err != nil || len(cached) < minCachedPromptBytes {
		return
	}

	// Hashed with the gateway's secret, so that the upstream cannot tell which
	// user or text an id stands for.
	hash := common.GenerateHMAC(fmt.Sprintf("claude cache session\n%d\n%s\n%q\n%s", gatewayUserID, request.Model, clientUserID, cached))
	session := fmt.Sprintf(`{"session_id":"%s"}`, uuid.NewSHA1(uuid.Nil, []byte(hash)))
	// This fails for an array, which is left for the upstream to reject.
	if metadata, err := sjson.SetBytes(request.Metadata, "user_id", session); err == nil {
		request.Metadata = metadata
	}
}
