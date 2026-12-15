package claude

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/tidwall/gjson"
)

const maxSignatureReplyBytes = 32 << 20

// Claim all fingerprints in one operation. Simultaneous requests on different
// workers must not both deliver the same signature. A rejected response does
// not reserve its other blocks. The hash tag is per channel, never per user.
var claimSignatures = redis.NewScript(`
 for _, k in ipairs(KEYS) do
   if redis.call("EXISTS", k) ~= 0 then return 0 end
 end
 for _, k in ipairs(KEYS) do redis.call("SET", k, "1", "EX", ARGV[1]) end
 return 1
`)

type replySignatures struct {
	values     []string
	serverTool bool
}

func (s *replySignatures) observe(block gjson.Result) {
	kind := block.Get("type").String()
	switch {
	case kind == "thinking":
		s.values = append(s.values, block.Get("signature").String())
	case kind == "server_tool_use", kind == "mcp_tool_use", strings.HasSuffix(kind, "_tool_result"):
		s.serverTool = true
	}
}

// Only the reply is examined. User-supplied history, text and tool arguments
// must never seed the ledger. No signature bytes or message text go to Redis.
func (s *replySignatures) claim(ctx context.Context, id int) (bool, error) {
	if len(s.values) == 0 {
		return true, nil
	}
	if !common.RedisEnabled || common.RDB == nil || len(s.values) > 256 {
		return false, fmt.Errorf("signature ledger unavailable")
	}
	keys := make([]string, len(s.values))
	for i, sig := range s.values {
		if sig == "" {
			return false, fmt.Errorf("incomplete signature")
		}
		keys[i] = fmt.Sprintf("claude:reply-signature:v1:{%d}:%s", id, common.GenerateHMAC("claude reply signature\n"+sig))
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	n, err := claimSignatures.Run(ctx, common.RDB, keys, int(issuedThinkingTTL/time.Second)).Int()
	return n == 1, err
}

// Capture the original wire bytes. The normal response path processes the
// winning attempt once, including tool accounting and signed-history recording.
func inspectSignatureReply(ctx context.Context, resp *http.Response, stream bool) (replySignatures, error) {
	var sigs replySignatures
	body := resp.Body
	closeBody := sync.OnceFunc(func() { _ = body.Close() })
	defer closeBody()
	stop := context.AfterFunc(ctx, closeBody)
	defer stop()
	var buf bytes.Buffer
	reader := io.LimitReader(body, maxSignatureReplyBytes+1)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		idleTimeout := time.Duration(constant.StreamingTimeout) * time.Second
		if idleTimeout <= 0 {
			idleTimeout = 5 * time.Minute
		}
		idle := time.AfterFunc(idleTimeout, closeBody)
		defer idle.Stop()
		if err := sigs.scan(io.TeeReader(reader, &buf), idle, idleTimeout); err != nil {
			return sigs, err
		}
	} else {
		if stream {
			return sigs, fmt.Errorf("expected a stream")
		}
		if _, err := buf.ReadFrom(reader); err != nil {
			return sigs, err
		}
		if buf.Len() > maxSignatureReplyBytes || !gjson.ValidBytes(buf.Bytes()) {
			return sigs, fmt.Errorf("invalid or oversized response")
		}
		msg := gjson.ParseBytes(buf.Bytes())
		if msg.Get("type").String() != "message" || !msg.Get("content").IsArray() || msg.Get("error").IsObject() {
			return sigs, fmt.Errorf("expected a message")
		}
		sigs.inspectMessage(msg)
	}
	if buf.Len() > maxSignatureReplyBytes || ctx.Err() != nil {
		return sigs, fmt.Errorf("oversized or cancelled response")
	}
	resp.Body = io.NopCloser(bytes.NewReader(buf.Bytes()))
	return sigs, nil
}

func (s *replySignatures) inspectMessage(msg gjson.Result) {
	msg.Get("content").ForEach(func(_, block gjson.Result) bool { s.observe(block); return true })
	if msg.Get("usage.server_tool_use").IsObject() || msg.Get("stop_reason").String() == "pause_turn" {
		s.serverTool = true
	}
}

// Read up to message_stop, not TCP EOF. A later block may contain a repeated
// signature or evidence of a server-side action, even after an earlier fresh one.
func (s *replySignatures) scan(r io.Reader, idle *time.Timer, timeout time.Duration) error {
	scanner := helper.NewStreamScanner(r, maxSignatureReplyBytes)
	pending := make(map[int64]*strings.Builder)
	started := false
	for scanner.Scan() {
		idle.Reset(timeout)
		line, ok := strings.CutPrefix(scanner.Text(), "data:")
		line = strings.TrimSpace(line)
		if !ok || line == "" {
			continue
		}
		if !gjson.Valid(line) {
			return fmt.Errorf("invalid stream event")
		}
		e := gjson.Parse(line)
		kind := e.Get("type").String()
		if !started && kind != "message_start" && kind != "ping" {
			return fmt.Errorf("invalid stream start")
		}
		index := e.Get("index").Int()
		switch kind {
		case "message_start":
			if started || !e.Get("message").IsObject() {
				return fmt.Errorf("invalid message start")
			}
			started = true
			s.inspectMessage(e.Get("message"))
		case "content_block_start":
			block := e.Get("content_block")
			if block.Get("type").String() == "thinking" {
				if pending[index] != nil {
					return fmt.Errorf("overlapping thinking blocks")
				}
				b := new(strings.Builder)
				b.WriteString(block.Get("signature").String())
				pending[index] = b
			} else {
				s.observe(block)
			}
		case "content_block_delta":
			if e.Get("delta.type").String() == "signature_delta" {
				b := pending[index]
				if b == nil {
					return fmt.Errorf("signature without a thinking block")
				}
				b.WriteString(e.Get("delta.signature").String())
			}
		case "content_block_stop":
			if b := pending[index]; b != nil {
				s.values = append(s.values, b.String())
				delete(pending, index)
			}
		case "message_delta":
			if e.Get("usage.server_tool_use").IsObject() || e.Get("delta.stop_reason").String() == "pause_turn" {
				s.serverTool = true
			}
		case "error":
			return fmt.Errorf("stream error")
		case "message_stop":
			if !started || len(pending) != 0 {
				return fmt.Errorf("incomplete thinking stream")
			}
			return nil
		}
	}
	return io.ErrUnexpectedEOF
}

// Hosted tools and MCP may have effects even if an intermediary left the
// corresponding blocks out of the reply. Only client functions are safe here.
func canRepeatPost(req *http.Request) bool {
	if req == nil || req.Method != http.MethodPost || req.GetBody == nil {
		return false
	}
	body, err := req.GetBody()
	if err != nil {
		return false
	}
	defer body.Close()
	var options struct {
		Tools []struct {
			Type string `json:"type"`
		} `json:"tools"`
		Servers []any `json:"mcp_servers"`
	}
	if common.DecodeJson(io.LimitReader(body, maxSignatureReplyBytes), &options) != nil || len(options.Servers) > 0 {
		return false
	}
	for _, t := range options.Tools {
		if t.Type != "" && t.Type != "custom" {
			return false
		}
	}
	return true
}

// Retry the exact accepted POST, not a reconstructed request or a new routing
// attempt. The request may already have gone through a parameter override.
func selectDistinctReply(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*http.Response, error) {
	ctx := c.Request.Context()
	settings := operation_setting.GetGeneralSetting()
	if info.IsStream && settings.PingIntervalEnabled && !info.DisablePing {
		stop := helper.StartStreamKeepAlive(c, time.Duration(settings.PingIntervalSeconds)*time.Second)
		defer stop()
	}
	const maxAttempts = 3
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		sigs, err := inspectSignatureReply(ctx, resp, info.IsStream)
		if err != nil {
			logger.LogWarn(c, common.LogText("Claude response inspection failed on channel %d", info.GetChannelID()))
			break
		}
		distinct, err := sigs.claim(ctx, info.GetChannelID())
		if err != nil {
			_ = resp.Body.Close()
			logger.LogWarn(c, common.LogText("Claude signature check unavailable on channel %d", info.GetChannelID()))
			break
		}
		if distinct && (attempt == 1 || len(sigs.values) > 0) {
			return resp, nil
		}
		_ = resp.Body.Close()
		if attempt == 1 {
			service.GetChannelConstraints(c).AddPin(dto.ChannelPin{
				ChannelId: info.GetChannelID(), Source: "claude_signature_dedup", RetryMode: dto.PinRetrySingleAttempt,
			})
		}
		if !distinct {
			logger.LogWarn(c, common.LogText("Claude duplicate reply blocked on channel %d, attempt %d", info.GetChannelID(), attempt))
		}
		original := resp.Request
		if attempt == maxAttempts || sigs.serverTool || ctx.Err() != nil || !canRepeatPost(original) {
			break
		}
		body, err := original.GetBody()
		if err != nil {
			break
		}
		req := original.Clone(ctx)
		req.Body = body
		resp, err = channel.DoRequest(c, req, info)
		if err != nil {
			break
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			break
		}
	}
	common.SetContextKey(c, constant.ContextKeyPublicAwsRequestId, "")
	return nil, types.WithClaudeError(types.ClaudeError{
		Type: "api_error", Message: i18n.T(c, i18n.MsgRelayTemporarilyUnavailable),
	}, http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
}
