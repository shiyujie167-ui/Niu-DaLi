package claude

import (
	"encoding/json"
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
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
