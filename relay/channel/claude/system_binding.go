package claude

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/pkg/cachex"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/gin-gonic/gin"
	"github.com/samber/hot"
	"github.com/tidwall/gjson"
)

// sessionSystemTTL is how long after its last request a session keeps its
// system prompt.
const sessionSystemTTL = time.Hour

const sessionSystemRejection = "[session_system_changed] at system: The system prompt changed within this session. Send the original system prompt, or start a new session."

var sessionHeaders = []string{"X-Claude-Code-Session-Id", "X-Session-Id", "Session-Id", "Session_id"}

var sessionSystems = sync.OnceValue(func() *cachex.HybridCache[string] {
	return newClaudeCache("claude_session_system:v1", cachex.StringCodec{}, sessionSystemTTL)
})

func newClaudeCache[V any](namespace cachex.Namespace, codec cachex.ValueCodec[V], ttl time.Duration) *cachex.HybridCache[V] {
	return cachex.NewHybridCache(cachex.HybridCacheConfig[V]{
		Namespace:    namespace,
		Redis:        common.RDB,
		RedisEnabled: func() bool { return common.RedisEnabled && common.RDB != nil },
		RedisCodec:   codec,
		Memory: func() *hot.HotCache[string, V] {
			return hot.NewHotCache[string, V](hot.LRU, 100_000).WithTTL(ttl).WithJanitor().Build()
		},
	})
}

// Isolate new canary records from the control token. A conversation started
// before enrollment can still use its original binding and tamper checks.
func claudeCheckKey(c *gin.Context, key string) string {
	if c == nil || !common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) {
		return key
	}
	return common.GenerateHMAC(fmt.Sprintf("strict claude token %d\n%s", common.GetContextKeyInt(c, constant.ContextKeyTokenId), key))
}

// systemBindingRejection returns the message for a request whose system prompt
// differs from the one its session started with, and "" for every other
// request. A session starts with the first request that the upstream accepts,
// see bindSessionSystem.
func systemBindingRejection(c *gin.Context, info *relaycommon.RelayInfo, request *dto.ClaudeRequest) string {
	key := sessionSystemKey(c, info, request)
	if key == "" {
		return ""
	}
	scoped := claudeCheckKey(c, key)
	bound, found, err := sessionSystems().Get(scoped)
	if err == nil && !found && scoped != key {
		bound, found, err = sessionSystems().Get(key)
	}
	if err != nil {
		logger.LogWarn(c, common.LogText("failed to read the system prompt of a Claude session: %v", err))
	}
	if !found || bound == systemHash(request) {
		return ""
	}
	return sessionSystemRejection
}

// bindSessionSystem binds the session to the system prompt of a request that
// the upstream accepted.
func bindSessionSystem(c *gin.Context, info *relaycommon.RelayInfo) {
	request, ok := info.Request.(*dto.ClaudeRequest)
	if !ok || contentText(request.System) == "" {
		return
	}
	key := sessionSystemKey(c, info, request)
	if key == "" {
		return
	}
	if err := sessionSystems().SetWithTTL(claudeCheckKey(c, key), systemHash(request), sessionSystemTTL); err != nil {
		logger.LogWarn(c, common.LogText("failed to save the system prompt of a Claude session: %v", err))
	}
}

// sessionSystemKey returns "" for a request that names no session.
//
// The agents of a coding client share a session but not a system prompt, so
// for a request with tools, or from Claude Code, the conversation's first
// message is part of the session.
func sessionSystemKey(c *gin.Context, info *relaycommon.RelayInfo, request *dto.ClaudeRequest) string {
	session := requestSession(c, request)
	if session == "" {
		return ""
	}
	conversation := ""
	if userAgent := c.Request.UserAgent(); len(request.Messages) > 0 && (request.Tools != nil ||
		strings.HasPrefix(userAgent, "claude-cli/") || strings.HasPrefix(userAgent, "claude-code/")) {
		conversation = contentText(request.Messages[0].Content)
	}
	return common.GenerateHMAC(fmt.Sprintf("claude session\n%d\n%s\n%q\n%s", info.UserId, info.OriginModelName, session, conversation))
}

func requestSession(c *gin.Context, request *dto.ClaudeRequest) string {
	for _, name := range sessionHeaders {
		if session := c.Request.Header.Get(name); session != "" {
			return session
		}
	}
	if session := gjson.GetBytes(request.Metadata, "session_id").String(); session != "" {
		return session
	}
	userID := gjson.GetBytes(request.Metadata, "user_id").String()
	if _, session, ok := strings.Cut(userID, "_session_"); ok {
		return session
	}
	return gjson.Get(userID, "session_id").String()
}

func systemHash(request *dto.ClaudeRequest) string {
	return common.GenerateHMAC("claude system\n" + contentText(request.System))
}

// contentText returns the text of a system prompt or of a message's content.
// It leaves out the billing header, which Claude Code changes on every request.
func contentText(content any) string {
	if text, ok := content.(string); ok {
		return text
	}
	blocks, _ := content.([]any)
	var texts []string
	for _, item := range blocks {
		block, _ := item.(map[string]any)
		if text, _ := block["text"].(string); text != "" && !strings.HasPrefix(text, "x-anthropic-billing-header:") {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n")
}
