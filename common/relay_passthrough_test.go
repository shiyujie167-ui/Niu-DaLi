package common

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRelayErrorPassthroughFor locks the operator-facing contract of the relay
// error pass-through switch.
//
// Requirements it encodes:
//   - the default forwards upstream errors, because a client cannot fix a call
//     it is not allowed to diagnose;
//   - X-Error-Passthrough is the positive spelling and X-Error-Passthrough
//     wins when both headers are present;
//   - X-Error-No is the negative spelling operators asked for, so "false" (and
//     an absent header) means pass-through;
//   - an unparsable value falls back to the global setting instead of silently
//     switching redaction back on.
func TestRelayErrorPassthroughFor(t *testing.T) {
	previous := RelayErrorPassthrough
	t.Cleanup(func() { RelayErrorPassthrough = previous })

	header := func(values map[string]string) func(string) string {
		headers := http.Header{}
		for name, value := range values {
			headers.Set(name, value)
		}
		return headers.Get
	}

	for _, tc := range []struct {
		name            string
		global          bool
		headers         map[string]string
		wantPassthrough bool
	}{
		{"default is pass-through", true, nil, true},
		{"global redaction is honoured", false, nil, false},
		{"positive header turns it off", true, map[string]string{"X-Error-Passthrough": "false"}, false},
		{"positive header turns it on", false, map[string]string{"X-Error-Passthrough": "true"}, true},
		{"positive header accepts 1", false, map[string]string{"X-Error-Passthrough": "1"}, true},
		{"positive header is case insensitive", true, map[string]string{"x-error-passthrough": "FALSE"}, false},
		{"legacy header true hides errors", true, map[string]string{"X-Error-No": "true"}, false},
		{"legacy header false passes errors through", false, map[string]string{"X-Error-No": "false"}, true},
		{"positive header wins when both are set", true, map[string]string{"X-Error-Passthrough": "true", "X-Error-No": "true"}, true},
		{"unparsable positive header keeps the global setting", true, map[string]string{"X-Error-Passthrough": "maybe"}, true},
		{"unparsable legacy header keeps the global setting", false, map[string]string{"X-Error-No": "sure"}, false},
		{"empty header keeps the global setting", true, map[string]string{"X-Error-Passthrough": ""}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			RelayErrorPassthrough = tc.global
			require.Equal(t, tc.wantPassthrough, RelayErrorPassthroughFor(header(tc.headers)))
		})
	}

	t.Run("nil getter reads the global setting", func(t *testing.T) {
		RelayErrorPassthrough = true
		require.True(t, RelayErrorPassthroughFor(nil))
		RelayErrorPassthrough = false
		require.False(t, RelayErrorPassthroughFor(nil))
	})
}

// TestPassthroughRelayJSONKeepsUpstreamDiagnostics separates the two jobs of the
// sanitizer: gateway provenance must never reach a client, upstream error text
// must whenever pass-through is on.
func TestPassthroughRelayJSONKeepsUpstreamDiagnostics(t *testing.T) {
	original := []byte(`{"error":{"type":"invalid_request_error","message":"upstream said no","metadata":{"hint":"keep"}},"channel_name":"private-provider","upstream_url":"https://private.invalid","system_fingerprint":"private-fingerprint","usage":{"cost":0.4},"usage_source":"private-worker"}`)

	clean := PassthroughRelayJSON(original, nil)
	require.Contains(t, string(clean), "upstream said no")
	require.Contains(t, string(clean), "invalid_request_error")
	require.Contains(t, string(clean), "keep")
	for _, leaked := range []string{"private-provider", "private.invalid", "private-fingerprint", `"usage_source"`, `"cost"`} {
		require.NotContains(t, string(clean), leaked)
	}
	// The caller's copy must be untouched so accounting still sees provenance.
	require.Contains(t, string(original), "private-provider")
}

// TestUpstreamNameMasksOnlyDistinctiveNames pins which upstream names error
// pass-through masks: the label in front of the public suffix of a configured
// host, never an official provider's name, an IP address or a short label that
// reads like an ordinary word.
func TestUpstreamNameMasksOnlyDistinctiveNames(t *testing.T) {
	for host, want := range map[string]string{
		"api.relayhub.net":    "relayhub",
		"api.relayhub.com.cn": "relayhub",
		"relayhub.cloud":      "relayhub",
		"API.RelayHub.net.":   "relayhub",
		"chat.data.com":       "",
		"10.0.3.7":            "",
		"api.moonshot.cn":     "",
		"localhost":           "",
	} {
		require.Equal(t, want, upstreamName(host), host)
	}
}

// TestIsUpstreamAccountError separates what an upstream says about the
// gateway's account there from what the client needs to fix its request.
func TestIsUpstreamAccountError(t *testing.T) {
	for _, message := range []string{
		"No permission to access group 【示例】专线-Gemini",
		"No available channel for model gemini-4-carbon under group 🟣 Gemini｜Demo (distributor)",
		"分组 Claude-Demo 下模型 claude-opus-4-8 无可用渠道（distributor）",
		`Model "claude-opus-5" is not supported by any configured account in this group`,
		"No available accounts: no available accounts",
		"No available Gemini accounts: no available accounts",
		"No healthy Grok OAuth account is currently available",
		"All available accounts are currently rate-limited. Please retry later.",
		"Concurrency limit exceeded for account, please retry later",
		"Insufficient user quota, remaining quota: ¥-0.12",
		"Insufficient account balance",
		"credit insufficient balance: balance=0 required=84",
		"Not enough quota to pre-consume for this request: ¥0.10 remaining, ¥0.20 required",
		"预扣费额度失败, 用户剩余额度: ＄0.10, 需要预扣费额度: ＄0.20",
		"余额不足，请前往 *** 充值",
		"API Key 所属分组已停用",
		"API key is disabled",
		"固定商家当前不可用。 原因：该商家渠道近期连续失败，正处于熔断冷却保护中。",
		"无可用token",
	} {
		assert.True(t, IsUpstreamAccountError(http.StatusBadRequest, message), message)
	}
	for _, message := range []string{
		"messages.1.content.0: Invalid `signature` in `thinking` block",
		"max_tokens: 200000 > 128000, which is the maximum allowed number of output tokens for claude-opus-4-8",
		"prompt is too long: 210000 tokens > 200000 maximum",
		"InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, ValidationException: Could not process image",
		"tools.0.name: 'No available accounts' is invalid",
		"status_code=400, tools[3].function.name: '查询账号余额' does not match pattern",
		"Invalid schema for function 'get_account': 'balance' is a required property",
		"内容审计命中风险规则，请调整输入后重试。如果强行触发风控，扣除全部余额。",
		"请求令牌数超过模型上限",
		"Upstream rate limit exceeded, please retry later",
	} {
		assert.False(t, IsUpstreamAccountError(http.StatusBadRequest, message), message)
	}
	assert.True(t, IsUpstreamAccountError(http.StatusUnauthorized, "Unauthorized"), "a client never authenticates at the upstream")
	assert.True(t, IsUpstreamAccountError(http.StatusPaymentRequired, "blocked"))
}

// TestHideUpstreamAccountErrors covers the error envelopes of upstream events.
// Only the error changes, and an error about the request loses nothing but the
// request IDs of the relays it passed.
func TestHideUpstreamAccountErrors(t *testing.T) {
	const general = "The model request failed. Contact support with the request ID. (request id: local-request)"
	for _, tc := range []struct{ name, event, want string }{
		{
			"error object", `{"error":{"message":"No permission to access group 示例分组","type":"new_api_error","param":"示例分组","code":"insufficient_user_quota"}}`,
			`{"error":{"message":"` + general + `","type":"api_error","code":"upstream_error"}}`,
		},
		{"error text", `{"error":"insufficient balance"}`, `{"error":"` + general + `","code":"upstream_error"}`},
		{
			"flat Responses event", `{"type":"error","sequence_number":3,"code":"insufficient_quota","message":"You exceeded your current quota"}`,
			`{"type":"error","sequence_number":3,"code":"upstream_error","message":"` + general + `"}`,
		},
		{
			"failed response", `{"type":"response.failed","response":{"id":"resp_1","error":{"code":"server_error","message":"No available accounts"}}}`,
			`{"type":"response.failed","response":{"id":"resp_1","error":{"type":"api_error","code":"upstream_error","message":"` + general + `"}}}`,
		},
		{
			"error about the request", `{"error":{"message":"max_tokens: Field required (request id: a) (request id: b)","type":"invalid_request_error","code":"invalid"}}`,
			`{"error":{"message":"max_tokens: Field required","type":"invalid_request_error","code":"invalid"}}`,
		},
		{"generated text", `{"error":null,"choices":[{"delta":{"content":"error: insufficient balance"}}]}`, `{"error":null,"choices":[{"delta":{"content":"error: insufficient balance"}}]}`},
	} {
		assert.JSONEq(t, tc.want, string(HideUpstreamAccountErrors([]byte(tc.event), "local-request")), tc.name)
	}
	assert.Equal(t, "not json: error", string(HideUpstreamAccountErrors([]byte("not json: error"), "local-request")))
}

// TestPublicRelayJSONRedactsWhenAsked is the mirror of the test above: the
// privacy policy still has to work when an operator turns pass-through off.
func TestPublicRelayJSONRedactsWhenAsked(t *testing.T) {
	original := []byte(`{"error":{"type":"invalid_request_error","message":"upstream said no"},"channel_name":"private-provider"}`)

	clean := string(PublicRelayJSON(original, "local-request", true))
	require.NotContains(t, clean, "upstream said no")
	require.Contains(t, clean, "local-request")
	require.NotContains(t, clean, "private-provider")
}
