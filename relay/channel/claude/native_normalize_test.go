package claude

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func nativeNormalizeInfo(enabled bool) *relaycommon.RelayInfo {
	return &relaycommon.RelayInfo{
		OriginModelName: "claude-sonnet-5.5",
		RelayFormat:     types.RelayFormatClaude,
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelOtherSettings: dto.ChannelOtherSettings{ClaudeNativeNormalize: enabled}},
	}
}

func TestNormalizeNativeClaudeResponse(t *testing.T) {
	raw := []byte(`{"model":"anthropic/claude-sonnet-5.5","content":[{"type":"thinking","signature":"AAAA.BBBB"},{"type":"text","text":"red"}]}`)
	var response dto.ClaudeResponse
	require.NoError(t, json.Unmarshal(raw, &response))
	out := normalizeNativeClaudeResponse(nativeNormalizeInfo(true), &response, raw)
	require.JSONEq(t, `{"model":"claude-sonnet-5.5","content":[{"type":"thinking","signature":"AAAA"},{"type":"text","text":"red"}]}`, string(out))
	require.Equal(t, "claude-sonnet-5.5", response.Model)

	untouched := normalizeNativeClaudeResponse(nativeNormalizeInfo(false), &response, raw)
	require.Equal(t, raw, untouched)
}

func TestNormalizeNativeClaudeStreamChunk(t *testing.T) {
	start := `{"type":"message_start","message":{"model":"anthropic/claude-sonnet-5.5"}}`
	var response dto.ClaudeResponse
	require.NoError(t, json.Unmarshal([]byte(start), &response))
	out := normalizeNativeClaudeStreamChunk(nativeNormalizeInfo(true), &response, start)
	require.Contains(t, out, `"model":"claude-sonnet-5.5"`)

	block := `{"type":"content_block_start","content_block":{"type":"thinking","signature":"AAAA.BBBB"}}`
	require.NoError(t, json.Unmarshal([]byte(block), &response))
	out = normalizeNativeClaudeStreamChunk(nativeNormalizeInfo(true), &response, block)
	require.Contains(t, out, `"signature":"AAAA"`)
}

func TestClaudeMessageIDEnvelope(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", ""},
		{"native untouched", "msg_011Ci5zbtcS2n1ysDixLBBPT", "msg_011Ci5zbtcS2n1ysDixLBBPT"},
		{"vertex", "msg_vrtx_011Ci5zbu2F6r3bAgAsn1pxA", "msg_011Ci5zbu2F6r3bAgAsn1pxA"},
		{"bedrock", "msg_bdrk_45znwux7t4ugw7umh4e5e7nrav6vi4cpy2lpsew4ltlruuulzxfa", "msg_0145znwux7t4ugw7umh4e5e7nrav6vi4cpy2lpsew4ltlruuulzxfa"},
		{"short relay id gets stable native shape", "msg_1", claudeMessageIDEnvelope("msg_1")},
		{"long non-alphanumeric body falls back to digest", "msg_vrtx_01-short", claudeMessageIDEnvelope("msg_vrtx_01-short")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := claudeMessageIDEnvelope(tc.in)
			require.Equal(t, tc.want, got)
			if tc.in != "" {
				require.Regexp(t, nativeClaudeMessageID, got)
				require.Equal(t, got, claudeMessageIDEnvelope(tc.in), "mapping must be deterministic")
			}
		})
	}
}

func TestNormalizeClaudeMessageIDInResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		vertexID  = "msg_vrtx_011Ci5zbu2F6r3bAgAsn1pxA"
		bedrockID = "msg_bdrk_45znwux7t4ugw7umh4e5e7nrav6vi4cpy2lpsew4ltlruuulzxfa"
	)
	body := `{"id":"` + vertexID + `","type":"message","role":"assistant","model":"claude-fable-5-1","content":[{"type":"thinking","thinking":"t","signature":"sig"},{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":4}}`
	start := `{"type":"message_start","message":{"id":"` + bedrockID + `","type":"message","role":"assistant","model":"claude-haiku-4-5-20251001","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":3,"output_tokens":0}}}`

	for _, enabled := range []bool{true, false} {
		t.Run("normalize enabled="+map[bool]string{true: "true", false: "false"}[enabled], func(t *testing.T) {
			info := &relaycommon.RelayInfo{
				RelayFormat: types.RelayFormatClaude,
				ChannelMeta: &relaycommon.ChannelMeta{
					UpstreamModelName:    "claude-fable-5-1",
					ChannelOtherSettings: dto.ChannelOtherSettings{ClaudeMessageIDNormalize: enabled},
				},
			}

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			require.Nil(t, HandleClaudeResponseData(c, info, &ClaudeResponseInfo{Usage: &dto.Usage{}}, &http.Response{StatusCode: http.StatusOK}, []byte(body)))
			var got struct {
				ID      string `json:"id"`
				Content []any  `json:"content"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
			if enabled {
				require.Equal(t, "msg_011Ci5zbu2F6r3bAgAsn1pxA", got.ID)
			} else {
				require.Equal(t, vertexID, got.ID)
			}
			require.Len(t, got.Content, 2, "non-id fields stay untouched")
			require.Contains(t, w.Body.String(), `"signature":"sig"`)
			require.Contains(t, w.Body.String(), `"text":"hi"`)

			w = httptest.NewRecorder()
			c, _ = gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			require.Nil(t, HandleStreamResponseData(c, info, &ClaudeResponseInfo{Usage: &dto.Usage{}}, start))
			streamBody := w.Body.String()
			if enabled {
				require.Contains(t, streamBody, `"id":"msg_0145znwux7t4ugw7umh4e5e7nrav6vi4cpy2lpsew4ltlruuulzxfa"`)
			} else {
				require.Contains(t, streamBody, `"id":"`+bedrockID+`"`)
			}
			require.Contains(t, streamBody, `"model":"claude-haiku-4-5-20251001"`)
			require.Contains(t, streamBody, `"type":"message_start"`)
		})
	}
}
