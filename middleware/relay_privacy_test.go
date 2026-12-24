package middleware_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay"
	"github.com/QuantumNous/new-api/relay/channel/claude"
	"github.com/QuantumNous/new-api/relay/channel/minimax"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	"github.com/QuantumNous/new-api/relay/channel/sub2api"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func privacyRouter(handler gin.HandlerFunc, middlewares ...gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set(common.RequestIdKey, "local-request")
		c.Header(common.RequestIdKey, "local-request")
		c.Header("Access-Control-Allow-Origin", "https://customer.example")
	})
	engine.Use(middlewares...)
	engine.POST("/test", middleware.RouteTag("relay"), handler)
	return engine
}

// withErrorRedaction runs a test under the privacy policy, where upstream error
// text is replaced by the template message. The gateway default is pass-through
// (common.RelayErrorPassthrough), so every test that asserts redaction has to
// ask for it explicitly.
func withErrorRedaction(t *testing.T) {
	t.Helper()
	previous := common.RelayErrorPassthrough
	common.RelayErrorPassthrough = false
	t.Cleanup(func() { common.RelayErrorPassthrough = previous })
}

// withErrorPassthrough pins the gateway default for tests that assert that
// upstream diagnostics reach the client untouched.
func withErrorPassthrough(t *testing.T) {
	t.Helper()
	previous := common.RelayErrorPassthrough
	common.RelayErrorPassthrough = true
	t.Cleanup(func() { common.RelayErrorPassthrough = previous })
}

// TestRelayErrorPassthroughForwardsUpstreamDiagnostics pins the default policy:
// a rejected request must reach the client with the upstream's own status and
// reason, because that reason is what the client needs to fix its call. Gateway
// provenance (channel, upstream host, cost) still never leaves the gateway.
func TestRelayErrorPassthroughForwardsUpstreamDiagnostics(t *testing.T) {
	withErrorPassthrough(t)

	const upstream = `{"error":{"type":"invalid_request_error","message":"claude-opus-5-5 requires adaptive thinking; omit thinking or use thinking.type=adaptive"},"channel_name":"private-provider","upstream_url":"https://private.invalid","system_fingerprint":"private-fingerprint"}`
	engine := privacyRouter(func(c *gin.Context) {
		c.Set("channel_id", 28)
		c.Data(http.StatusBadRequest, "application/json", []byte(upstream))
	})
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/test", nil))

	assert.Equal(t, http.StatusBadRequest, recorder.Code, "the upstream status must not be rewritten")
	assert.Contains(t, recorder.Body.String(), "requires adaptive thinking", "the upstream reason must reach the client")
	assert.Contains(t, recorder.Body.String(), "invalid_request_error", "the upstream error type must be preserved")
	for _, leaked := range []string{"private-provider", "private.invalid", "private-fingerprint"} {
		assert.NotContains(t, recorder.Body.String(), leaked, "gateway provenance must stay private")
	}
}

// TestRelayErrorPassthroughKeepsNonJSONErrorBodies covers the case that used to
// be flattened to a template: an HTML or plain-text error from the upstream is
// returned as-is, still under its own status code.
func TestRelayErrorPassthroughKeepsNonJSONErrorBodies(t *testing.T) {
	withErrorPassthrough(t)

	const body = "<html>rate limited by upstream</html>"
	engine := privacyRouter(func(c *gin.Context) {
		c.Set("channel_id", 28)
		c.Data(http.StatusTooManyRequests, "text/html", []byte(body))
	})
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/test", nil))

	assert.Equal(t, http.StatusTooManyRequests, recorder.Code)
	assert.Equal(t, body, recorder.Body.String())
}

// TestRelayErrorPassthroughHeaderOverride covers the per-request switch:
// X-Error-Passthrough is the positive spelling, X-Error-No the negative one the
// operators asked for, and an unparsable value must fall back to the global
// setting rather than silently enabling redaction.
func TestRelayErrorPassthroughHeaderOverride(t *testing.T) {
	const upstream = `{"error":{"type":"invalid_request_error","message":"upstream said no"}}`

	for _, tc := range []struct {
		name          string
		global        bool
		header, value string
		wantUpstream  bool
	}{
		{"global passthrough, no header", true, "", "", true},
		{"global redaction, no header", false, "", "", false},
		{"explicit passthrough off", true, common.RelayErrorPassthroughHeader, "false", false},
		{"explicit passthrough on", false, common.RelayErrorPassthroughHeader, "true", true},
		{"passthrough on wins over header in redaction mode", false, common.RelayErrorPassthroughHeader, "1", true},
		{"legacy X-Error-No true hides", true, common.RelayErrorPassthroughNoHeader, "true", false},
		{"legacy X-Error-No false passes through", false, common.RelayErrorPassthroughNoHeader, "false", true},
		{"unparsable value keeps the global setting", true, common.RelayErrorPassthroughHeader, "maybe", true},
		{"unparsable legacy value keeps the global setting", false, common.RelayErrorPassthroughHeader, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := common.RelayErrorPassthrough
			common.RelayErrorPassthrough = tc.global
			t.Cleanup(func() { common.RelayErrorPassthrough = previous })

			engine := privacyRouter(func(c *gin.Context) {
				c.Set("channel_id", 28)
				c.Data(http.StatusBadRequest, "application/json", []byte(upstream))
			})
			request := httptest.NewRequest(http.MethodPost, "/test", nil)
			if tc.header != "" && tc.value != "" {
				request.Header.Set(tc.header, tc.value)
			}
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			assert.Equal(t, http.StatusBadRequest, recorder.Code)
			if tc.wantUpstream {
				assert.Contains(t, recorder.Body.String(), "upstream said no")
			} else {
				assert.NotContains(t, recorder.Body.String(), "upstream said no")
				assert.Contains(t, recorder.Body.String(), "local-request")
			}
		})
	}
}

// TestRelayErrorPassthroughKeepsSSEErrorFrames checks the streaming path, where
// the sanitizer works frame by frame.
func TestRelayErrorPassthroughKeepsSSEErrorFrames(t *testing.T) {
	withErrorPassthrough(t)

	const frame = "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"upstream said no\"}}\n\n"
	engine := privacyRouter(func(c *gin.Context) {
		c.Set("channel_id", 28)
		c.Header("Content-Type", "text/event-stream")
		_, err := c.Writer.WriteString(frame)
		require.NoError(t, err)
		c.Writer.Flush()
	})
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/test", nil))

	assert.Contains(t, recorder.Body.String(), "upstream said no")
	assert.Contains(t, recorder.Body.String(), "event: error")

	previous := common.RelayErrorPassthrough
	common.RelayErrorPassthrough = false
	t.Cleanup(func() { common.RelayErrorPassthrough = previous })
	engine = privacyRouter(func(c *gin.Context) {
		c.Set("channel_id", 28)
		c.Header("Content-Type", "text/event-stream")
		_, err := c.Writer.WriteString(frame)
		require.NoError(t, err)
		c.Writer.Flush()
	})
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/test", nil))
	assert.NotContains(t, recorder.Body.String(), "upstream said no")
	assert.Contains(t, recorder.Body.String(), "local-request")
}

func TestRelayPrivacyAcrossProtocols(t *testing.T) {
	withErrorRedaction(t)
	for _, tc := range []struct{ name, body string }{
		{"chat", `{"id":"completion-id","model":"customer-model","choices":[{"message":{"content":"usage_source private-worker"}}],"system_fingerprint":"private-fingerprint","usage":{"total_tokens":10,"usage_source":"private-worker","usage_semantic":"estimated","cost":0.4,"billing_usage":{"source":"private-provider"}}}`},
		{"responses", `{"type":"response.completed","response":{"id":"response-id","system_fingerprint":"private-fingerprint","usage":{"input_tokens":10,"usage_source":"private-worker"}},"output":[{"text":"usage_source private-worker"}]}`},
		{"claude", `{"type":"message_start","message":{"id":"message-id","usage":{"input_tokens":10,"usage_source":"private-worker"}},"content":[{"text":"usage_source private-worker"}]}`},
		{"gemini-array", `[{"provider":"private-provider","candidates":[{"content":{"parts":[{"text":"usage_source private-worker"}]}}],"usageMetadata":{"totalTokenCount":10}}]`},
		{"task", `{"id":"public-task-id","status":"failed","fail_reason":"private-failure","channel_name":"private-provider","upstream_url":"https://private.invalid","data":{"text":"usage_source private-worker"}}`},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				var original string
				engine := privacyRouter(func(c *gin.Context) {
					c.Header("X-Railway-Edge", "private-platform")
					c.Writer.Header()["x-lowercase-provider"] = []string{"private-lowercase"}
					c.Header("X-Hikari-Trace", "private-trace")
					c.Header("X-New-Api-Version", "private-version")
					c.Header("X-Unknown-Provider", "private-unknown")
					c.Header("Server", "private-server")
					c.Header("Via", "private-proxy")
					c.Header("Set-Cookie", "private-cookie")
					c.Header("Access-Control-Allow-Origin", "https://private.invalid")
					c.Header(common.RequestIdKey, "private-request")
					c.Header("Retry-After", "3")
					original = tc.body
					if stream {
						c.Header("Content-Type", "text/event-stream")
						_, err := c.Writer.WriteString(": keepalive\n\nevent: response\ndata: " + tc.body[:len(tc.body)/2])
						require.NoError(t, err)
						c.Writer.Flush()
						_, err = c.Writer.WriteString(tc.body[len(tc.body)/2:] + "\n\ndata: [DONE]\n\n")
						require.NoError(t, err)
						c.Writer.Flush()
					} else {
						c.Header("Content-Type", "application/json")
						c.Header("Content-Length", fmt.Sprint(len(tc.body)))
						_, err := c.Writer.WriteString(tc.body[:len(tc.body)/2])
						require.NoError(t, err)
						c.Writer.Flush()
						_, err = c.Writer.WriteString(tc.body[len(tc.body)/2:])
						require.NoError(t, err)
					}
				})
				recorder := httptest.NewRecorder()
				engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/test", nil))
				assert.Equal(t, http.StatusOK, recorder.Code)
				assert.Equal(t, tc.body, original)
				for _, field := range []string{`"usage_source"`, `"usage_semantic"`, `"billing_usage"`, `"cost"`, `"system_fingerprint"`, `"provider"`, `"channel_name"`, `"upstream_url"`} {
					assert.NotContains(t, recorder.Body.String(), field)
				}
				assert.Contains(t, recorder.Body.String(), "usage_source private-worker", "generated content must be untouched")
				assert.NotContains(t, recorder.Body.String(), "private-failure")
				for _, name := range []string{"X-Railway-Edge", "X-Hikari-Trace", "X-New-Api-Version", "X-Unknown-Provider", "Server", "Via", "Set-Cookie"} {
					assert.Empty(t, recorder.Header().Get(name))
				}
				assert.NotContains(t, recorder.Header(), "x-lowercase-provider")
				assert.Equal(t, "local-request", recorder.Header().Get(common.RequestIdKey))
				assert.Equal(t, "https://customer.example", recorder.Header().Get("Access-Control-Allow-Origin"))
				assert.Equal(t, "3", recorder.Header().Get("Retry-After"))
				if stream {
					assert.Contains(t, recorder.Body.String(), "event: response")
					assert.Contains(t, recorder.Body.String(), "data: [DONE]")
				} else {
					assert.Equal(t, fmt.Sprint(recorder.Body.Len()), recorder.Header().Get("Content-Length"))
				}
			})
		}
	}
}

func TestRelayPrivacyClaudeBindingHeader(t *testing.T) {
	const header = "X-New-Api-Thinking-Binding"
	for _, tc := range []struct{ name, action, want string }{
		{"absent", "", ""},
		{"unrecognized", "enable_beta; extra=private", ""},
		{"JSON", "reject", "gateway; action=reject"},
		{"SSE", "enable_beta", "gateway; action=enable_beta"},
		{"JSON keep-alive", "enable_beta", "gateway; action=enable_beta"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := privacyRouter(func(c *gin.Context) {
				if tc.action != "" {
					common.SetContextKey(c, constant.ContextKeyClaudeBindingAction, tc.action)
				}
				c.Header(header, "upstream")
				c.Writer.Header()[strings.ToLower(header)] = []string{"duplicate"}
				c.Header("X-Provider", "private")
				switch tc.name {
				case "SSE":
					c.Header("Content-Type", "text/event-stream")
					c.Writer.Flush()
					_, err := c.Writer.WriteString("data: {\"type\":\"message_stop\"}\n\n")
					require.NoError(t, err)
					return
				case "JSON keep-alive":
					keepAlive, ok := c.Writer.(interface{ WriteJSONKeepAlive() error })
					require.True(t, ok)
					require.NoError(t, keepAlive.WriteJSONKeepAlive())
				default:
					// A JSON flush prepares the headers but does not commit them.
					c.Header("Content-Type", "application/json")
					c.Writer.Flush()
					c.Header(header, "late upstream")
				}
				c.Data(http.StatusOK, "application/json", []byte(`{"type":"message"}`))
			}, func(c *gin.Context) {
				c.Header(header, "stale")
			})
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/test", nil))
			result := recorder.Result()
			defer result.Body.Close()
			require.Equal(t, http.StatusOK, result.StatusCode)
			if tc.want == "" {
				assert.Empty(t, result.Header.Values(header))
			} else {
				assert.Equal(t, []string{tc.want}, result.Header.Values(header))
			}
			assert.NotContains(t, result.Header, strings.ToLower(header))
			assert.Empty(t, result.Header.Get("X-Provider"))
		})
	}
}

func TestKimiCacheUsageThroughRelayPrivacy(t *testing.T) {
	service.InitHttpClient()
	previousTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 10
	t.Cleanup(func() { constant.StreamingTimeout = previousTimeout })

	for _, tc := range []struct {
		name      string
		model     string
		ttl       string
		cache5m   string
		cache1h   string
		stream    bool
		malformed bool
	}{
		{name: "5m JSON", model: "kimi-k3.1-pro-highspeed", ttl: "5m", cache5m: "2048", cache1h: "0"},
		{name: "5m SSE", model: "kimi-k3.1-pro", ttl: "5m", cache5m: "2048", cache1h: "0", stream: true},
		{name: "1h JSON", model: "kimi-k3.1-pro-highspeed", ttl: "1h", cache5m: "0", cache1h: "2048"},
		{name: "1h SSE", model: "kimi-k3.1-pro", ttl: "1h", cache5m: "0", cache1h: "2048", stream: true},
		{name: "invalid values JSON", model: "kimi-k3.1-pro-highspeed", ttl: "1h", cache5m: "0", cache1h: "2048", malformed: true},
		{name: "invalid values SSE", model: "kimi-k3.1-pro", ttl: "1h", cache5m: "0", cache1h: "2048", stream: true, malformed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cacheOptions := fmt.Sprintf(`{"mode":"implicit","ttl":%q}`, tc.ttl)
			usage := fmt.Sprintf(`"usage":{"prompt_tokens":2300,"completion_tokens":1,"total_tokens":2301,"cache_creation":{"ephemeral_5m_input_tokens":%s,"ephemeral_1h_input_tokens":%s}}`, tc.cache5m, tc.cache1h)

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/v1/chat/completions", r.URL.Path)
				var request struct {
					CacheOptions common.RawMessage `json:"prompt_cache_options"`
				}
				if assert.NoError(t, common.DecodeJson(r.Body, &request)) {
					assert.JSONEq(t, cacheOptions, string(request.CacheOptions))
				}

				w.Header().Set("Server", "private-provider")
				w.Header().Set("Via", "private-proxy")
				w.Header().Set("X-Request-Id", "private-request")
				w.Header().Set("X-Client-Request-Id", "private-client-request")
				w.Header().Set("Set-Cookie", "private-cookie")
				w.Header().Set("Msh-Usage-Account", "private-account")
				w.Header().Set("Access-Control-Expose-Headers", "Msh-Usage-Account")
				w.Header().Set(common.KimiCacheWriteTokens5mHeader, tc.cache5m)
				w.Header().Set(common.KimiCacheWriteTokens1hHeader, tc.cache1h)
				if tc.malformed {
					w.Header().Set(common.KimiCacheWriteTokens5mHeader, "https://private.invalid")
					w.Header().Add(common.KimiCacheWriteTokens1hHeader, "2049")
				}

				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: {\"id\":\"completion-id\",\"model\":%q,\"provider\":\"private-provider\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"id\":\"completion-id\",\"model\":%q,\"choices\":[],%s}\n\ndata: [DONE]\n\n", tc.model, tc.model, usage)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"id":"completion-id","model":%q,"provider":"private-provider","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],%s}`, tc.model, usage)
			}))
			t.Cleanup(upstream.Close)

			engine := privacyRouter(func(c *gin.Context) {
				defer common.CleanupBodyStorage(c)
				const mode = relayconstant.RelayModeChatCompletions
				req, err := helper.GetAndValidateTextRequest(c, mode)
				require.NoError(t, err)
				info := &relaycommon.RelayInfo{
					ChannelMeta: &relaycommon.ChannelMeta{
						ChannelType:       constant.ChannelTypeSub2API,
						ChannelBaseUrl:    upstream.URL,
						UpstreamModelName: req.Model,
					},
					OriginModelName:    req.Model,
					RequestURLPath:     "/v1/chat/completions",
					RelayFormat:        types.RelayFormatOpenAI,
					RelayMode:          mode,
					IsStream:           tc.stream,
					ShouldIncludeUsage: true,
				}
				common.SetContextKey(c, constant.ContextKeyOriginalModel, req.Model)
				adaptor := &sub2api.Adaptor{}
				adaptor.Init(info)
				converted, err := adaptor.ConvertOpenAIRequest(c, info, req)
				require.NoError(t, err)
				body, err := common.Marshal(converted)
				require.NoError(t, err)
				resp, err := adaptor.DoRequest(c, info, bytes.NewReader(body))
				require.NoError(t, err)
				_, relayErr := adaptor.DoResponse(c, resp.(*http.Response), info)
				require.Nil(t, relayErr)
			}, middleware.CORS())

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(fmt.Sprintf(
				`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"OK"}],"prompt_cache_options":%s}`, tc.model, tc.stream, cacheOptions,
			)))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Origin", "https://customer.example")
			engine.ServeHTTP(recorder, request)

			result := recorder.Result()
			defer result.Body.Close()
			require.Equal(t, http.StatusOK, result.StatusCode)
			assert.Equal(t, "*", result.Header.Get("Access-Control-Allow-Origin"))
			assert.ElementsMatch(t, []string{common.KimiCacheWriteTokens5mHeader, common.KimiCacheWriteTokens1hHeader}, strings.Split(result.Header.Get("Access-Control-Expose-Headers"), ","))
			if tc.malformed {
				assert.Empty(t, result.Header.Values(common.KimiCacheWriteTokens5mHeader))
				assert.Empty(t, result.Header.Values(common.KimiCacheWriteTokens1hHeader))
			} else {
				assert.Equal(t, []string{tc.cache5m}, result.Header.Values(common.KimiCacheWriteTokens5mHeader))
				assert.Equal(t, []string{tc.cache1h}, result.Header.Values(common.KimiCacheWriteTokens1hHeader))
			}
			for _, header := range []string{"Server", "Via", "X-Request-Id", "X-Client-Request-Id", "Set-Cookie", "Msh-Usage-Account"} {
				assert.Empty(t, result.Header.Values(header), header)
			}
			assert.Equal(t, "local-request", result.Header.Get(common.RequestIdKey))
			assert.NotContains(t, recorder.Body.String(), "private-provider")
			assert.Contains(t, recorder.Body.String(), `"ephemeral_5m_input_tokens":`+tc.cache5m)
			assert.Contains(t, recorder.Body.String(), `"ephemeral_1h_input_tokens":`+tc.cache1h)
			if tc.stream {
				assert.Contains(t, recorder.Body.String(), "data: [DONE]")
			}
		})
	}
}

// TestRelayErrorPassthroughHidesUpstreamIdentity pins what error pass-through
// still hides, for every model: what leads a client to the upstream, its
// addresses and its name, and in a stream its errors about the gateway's
// account there. Official providers' names, the client's parameters including
// URLs it sent, and every other diagnostic reach the client with the upstream's
// status. A JSON error may be the gateway's own, about the client's balance or
// key, so the writer leaves those to service.PublicRelayError.
func TestRelayErrorPassthroughHidesUpstreamIdentity(t *testing.T) {
	withErrorPassthrough(t)
	const clientImage = "https://cdn.customer-site.com/cat.png"
	const requestBody = `{"model":"kimi-k3.1-pro","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https:\/\/cdn.customer-site.com\/cat.png"}}]}]}`
	const diagnostic = `{"error":{"type":"invalid_request_error","code":"invalid_request","param":"messages.content","message":"messages.content: cannot fetch https://cdn.customer-site.com/cat.png via https://ee.upstream-host.cn/v1/fetch (10.0.3.7:8080, gateway gw.upstream-host.cn)"}}`
	const named = `{"error":{"type":"invalid_request_error","message":"Video requires a server-verified Upstream-Host file reference"}}`
	const official = `{"error":{"type":"invalid_request_error","message":"not a valid moonshot flavored json schema"}}`
	const balance = `{"error":{"type":"new_api_error","code":"insufficient_user_quota","message":"用户额度不足, 剩余额度: ¥-0.003830 (request id: upstream-ref)"}}`
	const rejectedKey = `{"error":{"message":"Invalid API key.","type":"authentication_error","code":"invalid_api_key"}}`

	for _, tc := range []struct {
		name       string
		status     int
		body       string
		baseURL    string
		stream     bool
		final      bool // the gateway's own error ends the stream
		text       bool
		wantStatus int
		want       []string
		hidden     []string
	}{
		{
			name: "diagnostic keeps client parameters", status: http.StatusBadRequest, body: diagnostic, wantStatus: http.StatusBadRequest,
			want:   []string{"messages.content: cannot fetch " + clientImage, `"param":"messages.content"`, `"code":"invalid_request"`, "invalid_request_error"},
			hidden: []string{"upstream-host", "10.0.3.7"},
		},
		{
			name: "diagnostic in a stream", stream: true, body: diagnostic, wantStatus: http.StatusOK,
			want:   []string{"event: error", "cannot fetch " + clientImage},
			hidden: []string{"upstream-host", "10.0.3.7"},
		},
		{
			name: "upstream name", status: http.StatusBadRequest, body: named, wantStatus: http.StatusBadRequest,
			want:   []string{"Video requires a server-verified *** file reference"},
			hidden: []string{"Upstream-Host"},
		},
		{
			name: "official provider name", status: http.StatusBadRequest, baseURL: "https://api.moonshot.cn", body: official, wantStatus: http.StatusBadRequest,
			want: []string{"not a valid moonshot flavored json schema"},
		},
		{
			name: "balance error of the client", status: http.StatusForbidden, body: balance, wantStatus: http.StatusForbidden,
			want: []string{"用户额度不足, 剩余额度: ¥-0.003830 (request id: upstream-ref)", `"code":"insufficient_user_quota"`},
		},
		{
			name: "upstream balance error in a stream", stream: true, body: balance, wantStatus: http.StatusOK,
			want:   []string{"event: error", "The model request failed", "local-request"},
			hidden: []string{"额度", "insufficient_user_quota", "new_api_error", "upstream-ref"},
		},
		{
			name: "balance error of the client in a stream", stream: true, final: true, body: balance, wantStatus: http.StatusOK,
			want: []string{"event: error", "用户额度不足", "insufficient_user_quota"},
		},
		{
			name: "non-JSON balance error", status: http.StatusPaymentRequired, text: true, body: "Payment required: account balance is -3.20", wantStatus: http.StatusPaymentRequired,
			want: []string{"Payment required: account balance is -3.20"},
		},
		{
			name: "key error of the client", status: http.StatusUnauthorized, body: rejectedKey, wantStatus: http.StatusUnauthorized,
			want: []string{"Invalid API key.", `"code":"invalid_api_key"`, "authentication_error"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := privacyRouter(func(c *gin.Context) {
				baseURL := tc.baseURL
				if baseURL == "" {
					baseURL = "https://ee.upstream-host.cn"
				}
				common.SetContextKey(c, constant.ContextKeyOriginalModel, "kimi-k3.1-pro")
				common.SetContextKey(c, constant.ContextKeyChannelId, 1)
				common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, baseURL)
				common.SetContextKey(c, constant.ContextKeyRelayErrorFinal, tc.final)
				switch {
				case tc.stream:
					c.Header("Content-Type", "text/event-stream")
					_, err := c.Writer.WriteString("event: error\ndata: " + tc.body + "\n\n")
					require.NoError(t, err)
					c.Writer.Flush()
				case tc.text:
					c.Data(tc.status, "text/plain", []byte(tc.body))
				default:
					c.Data(tc.status, "application/json", []byte(tc.body))
				}
			})
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(requestBody)))

			assert.Equal(t, tc.wantStatus, recorder.Code)
			for _, want := range tc.want {
				assert.Contains(t, recorder.Body.String(), want)
			}
			for _, hidden := range tc.hidden {
				assert.NotContains(t, recorder.Body.String(), hidden)
			}
		})
	}
}

func TestKimiChatRequestValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const highspeed = "kimi-k3.1-pro-highspeed"
	const weatherTool = `{"type":"function","function":{"name":"get_weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}`
	const emptyEnumTool = `{"type":"function","function":{"name":"set_color","parameters":{"type":"object","properties":{"color":{"type":"string","enum":[]}},"required":["color"]}}}`
	for _, tc := range []struct {
		name       string
		model      string
		parameters string
		messages   string
		field      string
		valid      bool
		// forwarded replaces parameters in the expected re-encoded body when
		// validation canonicalizes the request.
		forwarded string
	}{
		{name: "omitted", model: highspeed, valid: true},
		{name: "default thinking accepts 1", model: highspeed, parameters: `,"temperature":1,"top_p":0.95`, valid: true},
		{name: "default thinking rejects 0.7", model: highspeed, parameters: `,"temperature":0.7`, field: "temperature"},
		{name: "thinking enabled rejects 0.6", model: highspeed, parameters: `,"thinking":{"type":"enabled"},"temperature":0.6`, field: "temperature"},
		{name: "thinking disabled accepts 0.6", model: highspeed, parameters: `,"thinking":{"type":"disabled"},"temperature":0.6,"top_p":0.95`, valid: true},
		{name: "thinking disabled rejects 1", model: highspeed, parameters: `,"thinking":{"type":"disabled"},"temperature":1`, field: "temperature"},
		{name: "effort none conflicts with thinking enabled", model: highspeed, parameters: `,"thinking":{"type":"enabled"},"reasoning_effort":"none","temperature":0.6`, field: "reasoning_effort"},
		{name: "effort none disables thinking for sampling", model: highspeed, parameters: `,"reasoning_effort":"none","temperature":0.6,"top_p":0.95`, valid: true, forwarded: `,"thinking":{"type":"disabled"},"temperature":0.6,"top_p":0.95`},
		{name: "effort none rejects thinking-on temperature", model: highspeed, parameters: `,"reasoning_effort":"none","temperature":1`, field: "temperature"},
		{name: "effort none with thinking disabled", model: "kimi-k3.1-pro", parameters: `,"thinking":{"type":"disabled"},"reasoning_effort":"none"`, valid: true, forwarded: `,"thinking":{"type":"disabled"}`},
		{name: "temperature zero in a streaming request", model: highspeed, parameters: `,"stream":true,"thinking":{"type":"disabled"},"temperature":0`, field: "temperature"},
		{name: "top_p 0.5", model: highspeed, parameters: `,"top_p":0.5`, field: "top_p"},
		{name: "thinking disabled rejects top_p 1", model: highspeed, parameters: `,"thinking":{"type":"disabled"},"top_p":1`, field: "top_p"},
		{name: "standard model keeps provider validation", model: "kimi-k3.1-pro", parameters: `,"temperature":0.7,"top_p":0.5`, valid: true},
		{name: "named tool with thinking", model: highspeed, parameters: `,"thinking":{"type":"enabled"},"tool_choice":{"type":"function","function":{"name":"lookup"}}`, field: "tool_choice"},
		{name: "named tool with default thinking", model: highspeed, parameters: `,"tool_choice":{"type":"function","function":{"name":"lookup"}}`, field: "tool_choice"},
		{name: "named tool with omitted thinking type", model: "kimi-k3.1-pro", parameters: `,"thinking":{},"tool_choice":{"type":"function","function":{"name":"lookup"}}`, field: "tool_choice"},
		{name: "named tool with effort", model: "kimi-k3.1-pro", parameters: `,"reasoning_effort":"high","tool_choice":{"type":"function","function":{"name":"lookup"}}`, field: "tool_choice"},
		{name: "named tool with thinking off", model: highspeed, parameters: `,"thinking":{"type":"disabled"},"tool_choice":{"type":"function","function":{"name":"lookup"}}`, valid: true},
		{name: "named tool with standard thinking off", model: "kimi-k3.1-pro", parameters: `,"thinking":{"type":"disabled"},"tool_choice":{"type":"function","function":{"name":"lookup"}}`, valid: true},
		{name: "named tool with effort none", model: "kimi-k3.1-pro", parameters: `,"reasoning_effort":"none","tool_choice":{"type":"function","function":{"name":"lookup"}}`, valid: true, forwarded: `,"thinking":{"type":"disabled"},"tool_choice":{"type":"function","function":{"name":"lookup"}}`},
		{name: "automatic tool with high effort preserved", model: highspeed, parameters: `,"thinking":{"type":"enabled","effort":"high"},"tool_choice":"auto"`, valid: true},
		{name: "uncallable tool dropped beside a callable one", model: "kimi-k3.1-pro", parameters: `,"tools":[` + weatherTool + `,` + emptyEnumTool + `],"tool_choice":"auto"`, valid: true, forwarded: `,"tools":[` + weatherTool + `],"tool_choice":"auto"`},
		{name: "nested uncallable tool leaves no tools", model: "kimi-k3.1-pro", parameters: `,"tools":[{"type":"function","function":{"name":"style","parameters":{"type":"object","properties":{"style":{"type":"object","properties":{"color":{"type":"string","enum":[]}},"required":["color"]}},"required":["style"]}}}],"tool_choice":"auto","max_tokens":400`, valid: true, forwarded: `,"max_tokens":400`},
		{name: "optional empty enum property removed", model: "kimi-k3.1-pro", parameters: `,"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object","properties":{"city":{"type":"string"},"unit":{"type":"string","enum":[]}},"required":["city"]}}}]`, valid: true, forwarded: `,"tools":[` + weatherTool + `]`},
		{name: "named uncallable tool", model: "kimi-k3.1-pro", parameters: `,"thinking":{"type":"disabled"},"tools":[` + emptyEnumTool + `],"tool_choice":{"type":"function","function":{"name":"set_color"}}`, field: "tool_choice"},
		{name: "required tool choice with only uncallable tools", model: highspeed, parameters: `,"tools":[` + emptyEnumTool + `],"tool_choice":"required"`, field: "tool_choice"},
		{name: "explicit cache mode", model: "kimi-k3.1-pro", parameters: `,"prompt_cache_options":{"mode":"explicit"}`, field: "prompt_cache_options.mode"},
		{name: "implicit cache mode", model: highspeed, parameters: `,"prompt_cache_options":{"mode":"implicit","ttl":"1h"}`, valid: true},
		{name: "unsupported cache ttl", model: highspeed, parameters: `,"prompt_cache_options":{"ttl":"2h"}`, field: "prompt_cache_options.ttl"},
		{name: "developer role", model: highspeed, messages: `[{"role":"developer","content":"hi"}]`, field: "messages[0].role"},
		{name: "standard model developer role", model: "kimi-k3.1-pro", messages: `[{"role":"developer","content":"hi"}]`, field: "messages[0].role"},
		{name: "partial assistant continuation", model: highspeed, messages: `[{"role":"user","content":"Continue"},{"role":"assistant","content":"Conclusion:","partial":true}]`, valid: true},
		{name: "partial explicitly disabled", model: "kimi-k3.1-pro", messages: `[{"role":"user","content":"Continue"},{"role":"assistant","content":"Conclusion:","partial":false}]`, valid: true},
		{name: "bare base64", model: highspeed, messages: `[{"role":"user","content":[{"type":"image_url","image_url":{"url":"aGVsbG8="}}]}]`, field: "messages[0].content"},
		{name: "image data URL", model: "kimi-k3.1-pro", messages: `[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,aGVsbG8="}}]}]`, valid: true},
		{name: "other model developer role", model: "gpt-4o", messages: `[{"role":"developer","content":"hi"}]`, valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const path = "/v1/chat/completions"
			messages := tc.messages
			if messages == "" {
				messages = `[{"role":"user","content":"hi"}]`
			}
			body := fmt.Sprintf(`{"model":%q,"messages":%s%s}`, tc.model, messages, tc.parameters)
			engine := gin.New()
			engine.POST(path, middleware.RouteTag("relay"), func(c *gin.Context) {
				defer common.CleanupBodyStorage(c)
				common.SetContextKey(c, constant.ContextKeyOriginalModel, tc.model)
				common.SetContextKey(c, constant.ContextKeyChannelId, 1)
				c.Set(common.RequestIdKey, "gateway-request")
				if !tc.valid {
					controller.Relay(c, types.RelayFormatOpenAI)
					return
				}
				parsed, err := helper.GetAndValidateTextRequest(c, relayconstant.RelayModeChatCompletions)
				require.NoError(t, err)
				forwarded, err := common.Marshal(parsed)
				require.NoError(t, err)
				expected := body
				if tc.forwarded != "" {
					expected = fmt.Sprintf(`{"model":%q,"messages":%s%s}`, tc.model, messages, tc.forwarded)
				}
				assert.JSONEq(t, expected, string(forwarded))
				c.Status(http.StatusNoContent)
			})
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set(common.RelayErrorPassthroughHeader, "true")
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if tc.valid {
				assert.Equal(t, http.StatusNoContent, recorder.Code)
				return
			}
			require.Equal(t, http.StatusBadRequest, recorder.Code)
			var response struct {
				Error *types.OpenAIError `json:"error"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			require.NotNil(t, response.Error)
			assert.Equal(t, "invalid_request_error", response.Error.Type)
			assert.Equal(t, "invalid_request", response.Error.Code)
			assert.Equal(t, tc.field, response.Error.Param)
			assert.NotEqual(t, common.PublicRelayFailureMessage("gateway-request"), response.Error.Message)
			assert.NotContains(t, response.Error.Message, "aGVsbG8=")
		})
	}
}

func TestKimiMessagesCacheTTLAndUsage(t *testing.T) {
	service.InitHttpClient()
	previousTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 10
	t.Cleanup(func() { constant.StreamingTimeout = previousTimeout })
	const model = "kimi-k3.1-pro"
	for _, tc := range []struct {
		name         string
		stream       bool
		cacheControl string
		wantTTL      string
		count        string
		wantSplit    bool
	}{
		{name: "1h JSON", wantTTL: "1h", count: "2048", wantSplit: true},
		{name: "1h SSE", stream: true, wantTTL: "1h", count: "2048", wantSplit: true},
		{name: "conflicting upstream counts", wantTTL: "1h", count: "2047"},
		{name: "explicit cache control wins", cacheControl: `,"cache_control":{"type":"ephemeral","ttl":"5m"}`, wantTTL: "5m", count: "2048", wantSplit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const usage = `"usage":{"input_tokens":12,"output_tokens":1,"cache_creation_input_tokens":2048,"cache_read_input_tokens":0}`
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/v1/messages", r.URL.Path)
				var request struct {
					CacheControl struct {
						Type string `json:"type"`
						TTL  string `json:"ttl"`
					} `json:"cache_control"`
					TTL *string `json:"ttl"`
				}
				if assert.NoError(t, common.DecodeJson(r.Body, &request)) {
					assert.Equal(t, tc.wantTTL, request.CacheControl.TTL)
					assert.Equal(t, "ephemeral", request.CacheControl.Type)
					assert.Nil(t, request.TTL)
				}
				w.Header().Set("X-Provider", "private-provider")
				w.Header().Set(common.KimiCacheWriteTokens5mHeader, "0")
				w.Header().Set(common.KimiCacheWriteTokens1hHeader, tc.count)
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_test\",\"model\":%q,%s}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},%s}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", model, usage, usage)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"type":"message","model":%q,"content":[{"type":"text","text":"OK"}],%s}`, model, usage)
			}))
			t.Cleanup(upstream.Close)

			engine := privacyRouter(func(c *gin.Context) {
				defer common.CleanupBodyStorage(c)
				req, err := helper.GetAndValidateClaudeRequest(c)
				require.NoError(t, err)
				info := &relaycommon.RelayInfo{
					ChannelMeta: &relaycommon.ChannelMeta{
						ChannelType:       constant.ChannelTypeSub2API,
						ChannelBaseUrl:    upstream.URL,
						UpstreamModelName: req.Model,
					},
					OriginModelName: req.Model,
					RequestURLPath:  "/v1/messages",
					RelayFormat:     types.RelayFormatClaude,
					IsStream:        tc.stream,
				}
				adaptor := &sub2api.Adaptor{}
				adaptor.Init(info)
				converted, err := adaptor.ConvertClaudeRequest(c, info, req)
				require.NoError(t, err)
				body, err := common.Marshal(converted)
				require.NoError(t, err)
				response, err := adaptor.DoRequest(c, info, bytes.NewReader(body))
				require.NoError(t, err)
				actual, relayErr := adaptor.DoResponse(c, response.(*http.Response), info)
				require.Nil(t, relayErr)
				reported := actual.(*dto.Usage)
				if tc.wantSplit {
					assert.Equal(t, 2048, reported.ClaudeCacheCreation1hTokens)
				} else {
					assert.Zero(t, reported.ClaudeCacheCreation1hTokens)
				}
				assert.Equal(t, 2048, reported.PromptTokensDetails.CachedCreationTokens)
			})
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(fmt.Sprintf(
				`{"model":%q,"messages":[{"role":"user","content":"hi"}],"max_tokens":32,"ttl":"1h","stream":%t%s}`, model, tc.stream, tc.cacheControl,
			)))
			request.Header.Set("Content-Type", "application/json")
			engine.ServeHTTP(recorder, request)
			response := recorder.Result()
			defer response.Body.Close()
			require.Equal(t, http.StatusOK, response.StatusCode)
			assert.Equal(t, "0", response.Header.Get(common.KimiCacheWriteTokens5mHeader))
			assert.Equal(t, tc.count, response.Header.Get(common.KimiCacheWriteTokens1hHeader))
			assert.Empty(t, response.Header.Get("X-Provider"))
			if tc.wantSplit {
				assert.Contains(t, recorder.Body.String(), `"ephemeral_1h_input_tokens":2048`)
			} else {
				assert.NotContains(t, recorder.Body.String(), `"ephemeral_1h_input_tokens"`)
			}
			if tc.stream {
				assert.Contains(t, recorder.Body.String(), "event: message_stop")
			}
		})
	}
}

func TestRelayPrivacyKeepsImageAccountingAndBinaryMedia(t *testing.T) {
	const body = `{"data":[{"b64_json":"original-image"}],"usage":{"input_tokens":19,"output_tokens":1056,"total_tokens":1075,"usage_source":"private-worker","usage_semantic":"estimated"}}`
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			engine := privacyRouter(func(c *gin.Context) {
				response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}, common.RequestIdKey: []string{"upstream-request"}}, Body: io.NopCloser(strings.NewReader(body))}
				info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}, IsStream: stream}
				if stream {
					usage, err := openai.OpenaiImageStreamHandler(c, info, response)
					require.Nil(t, err)
					require.NotNil(t, usage)
					assert.Equal(t, "private-worker", usage.UsageSource)
					assert.Equal(t, 1056, usage.CompletionTokens)
				} else {
					usage, err := openai.OpenaiImageHandler(c, info, response)
					require.Nil(t, err)
					require.NotNil(t, usage)
					assert.Equal(t, "private-worker", usage.UsageSource)
					assert.Equal(t, 1056, usage.CompletionTokens)
					assert.Equal(t, "upstream-request", c.GetString(common.UpstreamRequestIdKey))
				}
			})
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, httptest.NewRequest("POST", "/test", nil))
			assert.NotContains(t, recorder.Body.String(), "private-worker")
			assert.NotContains(t, recorder.Body.String(), "usage_semantic")
			assert.Contains(t, recorder.Body.String(), "original-image")
			assert.Contains(t, recorder.Body.String(), `"output_tokens":1056`)
		})
	}
	engine := privacyRouter(func(c *gin.Context) { c.Data(200, "audio/mpeg", []byte("audio\x00\xffprivate-worker")) })
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest("POST", "/test", nil))
	assert.Equal(t, []byte("audio\x00\xffprivate-worker"), recorder.Body.Bytes())
	for _, name := range []string{"Content-Type", "Retry-After", "X-Reasoning-Included", "X-Codex-Turn-State"} {
		assert.True(t, service.ShouldCopyUpstreamHeader(nil, name, []string{"value"}))
	}
	assert.False(t, service.ShouldCopyUpstreamHeader(nil, "X-New-Api-Version", []string{"value"}))
	assert.False(t, service.ShouldCopyUpstreamHeader(nil, "Content-Type", nil))
}

func TestRelayPrivacyHidesErrorDiagnostics(t *testing.T) {
	withErrorRedaction(t)
	for _, tc := range []struct {
		name              string
		status            int
		contentType, body string
		wantJSON          string
	}{
		{"json", 502, "application/json", `{"error":{"message":"Post https://private.invalid: secret","code":"private-provider","metadata":{"key":"secret"}},"debug":"private-worker"}`, ""},
		{"html", 429, "text/html", "<html>private-provider secret</html>", ""},
		{"sse", 200, "text/event-stream", "event: error\ndata: {\"type\":\"error\",\"error\":{\"code\":\"response_not_found\",\"message\":\"private-provider secret\"}}\n\n", ""},
		{"malformed", 200, "application/json", "{broken private-provider secret", ""},
		{"task-error", 400, "application/json", `{"code":"fail_to_fetch_task","message":"private-provider secret","data":{"debug":"private-worker secret"}}`, `{"error":{"type":"api_error","code":"upstream_error","message":"The model request failed. Contact support with the request ID. (request id: local-request)"}}`},
		{"standard-error", 400, "application/json", `{"error":{"type":"invalid_request_error","code":"invalid_input","message":"private-provider secret"},"debug":"private-worker"}`, `{"error":{"type":"invalid_request_error","code":"invalid_input","message":"The model request failed. Contact support with the request ID. (request id: local-request)"}}`},
		{"empty-error", 400, "application/json", `{"error":{},"debug":"private-worker secret"}`, `{"error":{"type":"api_error","code":"upstream_error","message":"The model request failed. Contact support with the request ID. (request id: local-request)"}}`},
		{"null-error", 400, "application/json", `{"error":null,"message":"private-worker secret"}`, `{"error":{"type":"api_error","code":"upstream_error","message":"The model request failed. Contact support with the request ID. (request id: local-request)"}}`},
		{"empty-string-error", 400, "application/json", `{"error":"","message":"private-worker secret"}`, `{"error":{"type":"api_error","code":"upstream_error","message":"The model request failed. Contact support with the request ID. (request id: local-request)"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := privacyRouter(func(c *gin.Context) {
				c.Set("channel_id", 38)
				c.Data(tc.status, tc.contentType, []byte(tc.body))
			})
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, httptest.NewRequest("POST", "/test", nil))
			assert.NotContains(t, recorder.Body.String(), "private-")
			assert.NotContains(t, recorder.Body.String(), "secret")
			assert.Contains(t, recorder.Body.String(), "local-request")
			if tc.wantJSON != "" {
				assert.JSONEq(t, tc.wantJSON, recorder.Body.String())
			}
			if tc.contentType == "text/event-stream" {
				assert.Contains(t, recorder.Body.String(), "response_not_found")
			} else if tc.status >= 400 {
				assert.Equal(t, tc.status, recorder.Code)
			} else {
				assert.Equal(t, 502, recorder.Code)
			}
		})
	}
	// WebSocket callers use the same sanitizer on a client-only copy.
	original := []byte(`{"type":"response.done","response":{"id":"resume-id","usage":{"total_tokens":7,"usage_source":"private-worker"}}}`)
	clean := common.PublicRelayJSON(original, "request", false)
	assert.NotContains(t, string(clean), "private-worker")
	assert.Contains(t, string(clean), "resume-id")
	assert.Contains(t, string(original), "private-worker")
	multiline := []byte("event: message\r\ndata: {\"usage\":\r\ndata: {\"total_tokens\":7,\"usage_source\":\"private-worker\"}}\r\n\r\n")
	result := common.PublicRelaySSE(multiline, "request", true, nil)
	assert.NotContains(t, string(result), "private-worker")
	assert.Contains(t, string(result), "event: message")
	assert.Contains(t, string(result), `"total_tokens":7`)
}

func TestRelayPrivacyProxiesAudioWithoutDisclosingTheDownloadHost(t *testing.T) {
	fetch := system_setting.GetFetchSetting()
	previous := *fetch
	t.Cleanup(func() { *fetch = previous; service.InitHttpClient() })
	fetch.AllowPrivateIp = true
	fetch.AllowedPorts = []string{"1-65535"}
	service.InitHttpClient()
	audio := []byte("audio\x00\xff")
	downloads := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads++
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/audio", http.StatusFound)
			return
		}
		w.Header().Set("X-Private-Upstream", "hidden")
		_, _ = w.Write(audio)
	}))
	defer upstream.Close()
	engine := privacyRouter(func(c *gin.Context) {
		body, err := common.Marshal(map[string]any{"data": map[string]any{"audio": upstream.URL + "/redirect"}, "extra_info": map[string]any{"usage_characters": 5}})
		require.NoError(t, err)
		response := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(body)))}
		info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}, RelayMode: relayconstant.RelayModeAudioSpeech}
		_, apiErr := (&minimax.Adaptor{}).DoResponse(c, response, info)
		if !fetch.AllowPrivateIp {
			require.NotNil(t, apiErr)
			c.JSON(502, gin.H{"error": apiErr.ToOpenAIError()})
			return
		}
		require.Nil(t, apiErr)
	})
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest("POST", "/test", nil))
	assert.Equal(t, 200, recorder.Code)
	assert.Equal(t, audio, recorder.Body.Bytes())
	assert.Equal(t, 2, downloads)
	assert.Empty(t, recorder.Header().Get("Location"))
	assert.Empty(t, recorder.Header().Get("X-Private-Upstream"))
	fetch.AllowPrivateIp = false
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest("POST", "/test", nil))
	assert.Equal(t, 502, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), upstream.URL)
	assert.Equal(t, 2, downloads, "private addresses must be blocked before fetching")
}

func TestRelayPrivacyLeavesLocalValidationAndPricingIntact(t *testing.T) {
	engine := privacyRouter(func(c *gin.Context) {
		c.JSON(400, gin.H{"error": gin.H{"type": "new_api_error", "code": "invalid_request", "message": "n must be between 1 and 128"}})
	})
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest("POST", "/test", nil))
	assert.Contains(t, recorder.Body.String(), "n must be between 1 and 128")
	engine = gin.New()
	engine.GET("/api/pricing", middleware.RouteTag("api"), func(c *gin.Context) {
		c.JSON(200, gin.H{"billing_expr": "customer-price-expression", "group_ratio": 1})
	})
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest("GET", "/api/pricing", nil))
	assert.JSONEq(t, `{"billing_expr":"customer-price-expression","group_ratio":1}`, recorder.Body.String())
	for _, frame := range []string{"event: error\ndata: private-worker secret\n\n", "event: error\ndata: {\"message\":\"private-worker secret\"}\n\n"} {
		clean := common.PublicRelaySSE([]byte(frame), "local-request", true, nil)
		assert.NotContains(t, string(clean), "private-worker")
		assert.NotContains(t, string(clean), "secret")
		assert.Contains(t, string(clean), "local-request")
	}
	engine = privacyRouter(func(c *gin.Context) {
		c.Header("Content-Type", "audio/mpeg")
		_, err := c.Writer.Write([]byte("partial-audio"))
		require.NoError(t, err)
		c.Writer.Flush()
		c.JSON(502, gin.H{"error": gin.H{"message": "https://private.invalid"}})
	})
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest("POST", "/test", nil))
	assert.Equal(t, "partial-audio", recorder.Body.String())
}

func TestClaudeJSONKeepAlive(t *testing.T) {
	withErrorPassthrough(t)
	service.InitHttpClient()
	const (
		answer      = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
		rejection   = `{"type":"error","error":{"type":"overloaded_error","message":"busy at https://private.invalid/v1"}}`
		clientError = `{"type":"error","error":{"type":"api_error","message":"busy at https://***"}}`
		interval    = 30 * time.Second
	)
	tests := []struct {
		name string
		off  bool
		// waited is how long the client has waited when the upstream is called.
		waited time.Duration
		// headersFirst is an upstream that sends its headers ahead of its body.
		headersFirst   bool
		upstreamStatus int
		upstreamBody   string
		wantKeepAlive  bool
		wantStatus     int
		wantBody       string
	}{
		{"a wait for the upstream to answer", false, interval, false, http.StatusOK, answer, true, http.StatusOK, answer},
		{"a wait for the upstream's body", false, interval - 200*time.Millisecond, true, http.StatusOK, answer, true, http.StatusOK, answer},
		{"an error after a wait", false, interval, false, http.StatusServiceUnavailable, rejection, true, http.StatusOK, clientError},
		{"an error at once", false, 0, false, http.StatusServiceUnavailable, rejection, false, http.StatusServiceUnavailable, clientError},
		{"a wait past the limit", false, 11 * time.Minute, false, http.StatusOK, answer, false, http.StatusOK, answer},
		{"a channel without the setting", true, interval, false, http.StatusOK, answer, false, http.StatusOK, answer},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			release := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Upstream-Trace", "private")
				if tt.headersFirst {
					w.WriteHeader(tt.upstreamStatus)
					w.(http.Flusher).Flush()
				}
				if tt.wantKeepAlive {
					select {
					case <-release:
					case <-time.After(5 * time.Second):
					}
				}
				if !tt.headersFirst {
					w.WriteHeader(tt.upstreamStatus)
				}
				_, _ = io.WriteString(w, tt.upstreamBody)
			}))
			defer upstream.Close()
			gateway := httptest.NewServer(privacyRouter(func(c *gin.Context) {
				common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "https://private.invalid")
				info := &relaycommon.RelayInfo{
					StartTime:   time.Now().Add(-tt.waited),
					RelayFormat: types.RelayFormatClaude,
					ChannelMeta: &relaycommon.ChannelMeta{ChannelBaseUrl: upstream.URL},
				}
				info.ChannelOtherSettings.ClaudeJSONKeepAlive = !tt.off
				adaptor := &claude.Adaptor{}
				response, err := adaptor.DoRequest(c, info, strings.NewReader("{}"))
				if !assert.NoError(t, err) {
					return
				}
				resp := response.(*http.Response)
				if resp.StatusCode == http.StatusOK {
					_, apiError := adaptor.DoResponse(c, resp, info)
					assert.Nil(t, apiError)
					return
				}
				apiError := service.RelayErrorHandler(c.Request.Context(), resp, false)
				c.JSON(apiError.StatusCode, gin.H{"type": "error", "error": gin.H{"type": "api_error", "message": apiError.Error()}})
			}))
			defer gateway.Close()

			client := &http.Client{Timeout: 10 * time.Second}
			response, err := client.Post(gateway.URL+"/test", "application/json", strings.NewReader("{}"))
			require.NoError(t, err)
			defer response.Body.Close()
			if tt.wantKeepAlive {
				blank := make([]byte, 1)
				_, err = io.ReadFull(response.Body, blank)
				require.NoError(t, err)
				require.Equal(t, "\n", string(blank))
				close(release)
			}
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)

			assert.Equal(t, tt.wantStatus, response.StatusCode)
			assert.JSONEq(t, tt.wantBody, string(body))
			assert.True(t, strings.HasPrefix(string(body), "{"), "only a wait is answered with a blank line")
			assert.Contains(t, response.Header.Get("Content-Type"), "application/json")
			assert.Equal(t, "local-request", response.Header.Get(common.RequestIdKey))
			assert.Empty(t, response.Header.Get("X-Upstream-Trace"))
		})
	}
}

// TestClaudeUpstreamRejections covers claude_upstream_rejections: the upstream
// answers requests the gateway would reject, and its AWS request ID reaches the
// client and the error log with its error.
func TestClaudeUpstreamRejections(t *testing.T) {
	withErrorPassthrough(t)
	service.InitHttpClient()
	const (
		awsID     = "9a95aa51-7349-4fc2-b838-297c50bdc927"
		rejection = "InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: " + awsID + ", ValidationException: rejected"
		negative  = `{"model":"claude-opus-5-5","max_tokens":-1,"messages":[{"role":"user","content":"hi"}]}`
		badRole   = `{"model":"claude-opus-5-5","max_tokens":16,"messages":[{"role":"invalid_role","content":"hi"}]}`
		valid     = `{"model":"claude-opus-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	)
	for _, tc := range []struct {
		name          string
		on            bool
		request       string
		wantMaxTokens string
		wantRole      string
		wantError     string
	}{
		{"negative max_tokens", true, negative, "-1", "user", rejection},
		{"unknown role", true, badRole, "16", "invalid_role", rejection},
		{"valid request", true, valid, "16", "user", rejection},
		{"negative max_tokens, off", false, negative, "", "", "cannot unmarshal number -1"},
		{"unknown role, off", false, badRole, "", "", "is not a valid role"},
		{"valid request, off", false, valid, "16", "user", rejection},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []byte
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var err error
				sent, err = io.ReadAll(r.Body)
				assert.NoError(t, err)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Amzn-Requestid", awsID)
				w.Header().Set("X-Provider", "private-provider")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, rejection)
			}))
			defer upstream.Close()

			var loggedID string
			engine := privacyRouter(func(c *gin.Context) {
				defer common.CleanupBodyStorage(c)
				common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeAnthropic)
				common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, upstream.URL)
				common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{ClaudeUpstreamRejections: tc.on})
				common.SetContextKey(c, constant.ContextKeyOriginalModel, "claude-opus-5-5")
				request, err := helper.GetAndValidateRequest(c, types.RelayFormatClaude)
				if err == nil {
					info := relaycommon.GenRelayInfoClaude(c, request)
					err = relay.ClaudeHelper(c, info)
				}
				loggedID = c.GetString(common.UpstreamRequestIdKey)
				c.JSON(http.StatusBadRequest, gin.H{"type": "error", "error": gin.H{"type": "invalid_request_error", "message": err.Error()}})
			})
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(tc.request))
			request.Header.Set("Content-Type", "application/json")
			engine.ServeHTTP(recorder, request)

			assert.Equal(t, http.StatusBadRequest, recorder.Code)
			assert.Contains(t, recorder.Body.String(), tc.wantError)
			assert.Equal(t, tc.wantMaxTokens, gjson.GetBytes(sent, "max_tokens").Raw)
			assert.Equal(t, tc.wantRole, gjson.GetBytes(sent, "messages.0.role").String())
			wantLogged, wantShown := "", ""
			if sent != nil {
				wantLogged = awsID
			}
			if tc.on {
				wantShown = awsID
			}
			assert.Equal(t, wantLogged, loggedID)
			assert.Equal(t, wantShown, recorder.Header().Get("X-Amzn-Requestid"))
			assert.Equal(t, wantShown, recorder.Header().Get("Request-Id"))
			assert.Equal(t, "local-request", recorder.Header().Get(common.RequestIdKey))
			assert.Empty(t, recorder.Header().Get("X-Provider"))
		})
	}

	engine := privacyRouter(func(c *gin.Context) {
		common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{ClaudeUpstreamRejections: true})
		common.SetContextKey(c, constant.ContextKeyPublicAwsRequestId, awsID)
		c.JSON(http.StatusOK, gin.H{})
	})
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/test", nil))
	assert.Empty(t, recorder.Header().Get("X-Amzn-Requestid"), "only errors show the ID")
}

// TestClaudeAWSRequestID covers claude_aws_request_id: every reply names the
// AWS request it came from, and no other request.
func TestClaudeAWSRequestID(t *testing.T) {
	previousTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = previousTimeout })
	service.InitHttpClient()
	const (
		awsID  = "9a95aa51-7349-4fc2-b838-297c50bdc927"
		answer = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":17,"output_tokens":3}}`
		stream = "event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5","usage":{"input_tokens":17,"output_tokens":1}}}` + "\n\n" +
			"event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}` + "\n\n" +
			"event: message_stop\ndata: " + `{"type":"message_stop"}` + "\n\n"
	)
	for _, tc := range []struct {
		name       string
		on         bool
		path       string
		stream     bool
		status     int
		upstreamID string
		want       string
	}{
		{"json", true, "/v1/messages", false, http.StatusOK, awsID, awsID},
		{"stream", true, "/v1/messages", true, http.StatusOK, awsID, awsID},
		{"error", true, "/v1/messages", false, http.StatusBadRequest, awsID, awsID},
		{"token count", true, "/v1/messages/count_tokens", false, http.StatusOK, awsID, awsID},
		{"token count estimated here", true, "/v1/messages/count_tokens", false, http.StatusNotFound, awsID, ""},
		{"no upstream ID", true, "/v1/messages", false, http.StatusOK, "", ""},
		{"not an AWS ID", true, "/v1/messages", false, http.StatusOK, "private-provider", ""},
		{"json, off", false, "/v1/messages", false, http.StatusOK, awsID, ""},
		{"stream, off", false, "/v1/messages", true, http.StatusOK, awsID, ""},
		{"error, off", false, "/v1/messages", false, http.StatusBadRequest, awsID, ""},
		{"token count, off", false, "/v1/messages/count_tokens", false, http.StatusOK, awsID, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tc.path, r.URL.Path)
				if tc.upstreamID != "" {
					w.Header().Set("X-Amzn-Requestid", tc.upstreamID)
				}
				w.Header().Set("X-Provider", "private")
				body := answer
				if strings.HasSuffix(tc.path, "/count_tokens") {
					body = `{"input_tokens":123}`
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					body = stream
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, body)
			}))
			defer upstream.Close()
			engine := privacyRouter(func(c *gin.Context) {
				defer common.CleanupBodyStorage(c)
				common.SetContextKey(c, constant.ContextKeyOriginalModel, "claude-opus-5")
				require.Nil(t, middleware.SetupContextForSelectedChannel(c, &model.Channel{
					Type: constant.ChannelTypeAnthropic, Key: "fixture", BaseURL: &upstream.URL,
					OtherSettings: fmt.Sprintf(`{"claude_aws_request_id":%t}`, tc.on),
				}, "claude-opus-5"))
				if strings.HasSuffix(tc.path, "/count_tokens") {
					controller.CountClaudeTokens(c)
					return
				}
				request, err := helper.GetAndValidateRequest(c, types.RelayFormatClaude)
				require.NoError(t, err)
				info := relaycommon.GenRelayInfoClaude(c, request)
				info.InitChannelMeta(c)
				adaptor := &claude.Adaptor{}
				resp, err := adaptor.DoRequest(c, info, strings.NewReader("{}"))
				require.NoError(t, err)
				if tc.status != http.StatusOK {
					c.JSON(tc.status, gin.H{"type": "error", "error": gin.H{"type": "invalid_request_error", "message": "rejected"}})
					return
				}
				_, apiErr := adaptor.DoResponse(c, resp.(*http.Response), info)
				require.Nil(t, apiErr)
			})
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(fmt.Sprintf(`{"model":"claude-opus-5","max_tokens":16,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`, tc.stream)))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Amzn-Requestid", "0b7c1f0e-3f3c-4a57-9a0b-6d1f7f1f2a11")
			engine.ServeHTTP(recorder, request)

			assert.Equal(t, tc.want, recorder.Header().Get("X-Amzn-Requestid"))
			assert.Empty(t, recorder.Header().Get("Request-Id"))
			assert.Empty(t, recorder.Header().Get("X-Provider"))
			assert.Equal(t, "local-request", recorder.Header().Get(common.RequestIdKey))
		})
	}

	// The second channel answers without asking its upstream.
	engine := privacyRouter(func(c *gin.Context) {
		common.SetContextKey(c, constant.ContextKeyPublicAwsRequestId, awsID)
		require.Nil(t, middleware.SetupContextForSelectedChannel(c, &model.Channel{
			Type: constant.ChannelTypeAnthropic, Key: "fixture", OtherSettings: `{"claude_aws_request_id":true}`,
		}, "claude-opus-5"))
		c.JSON(http.StatusOK, gin.H{})
	})
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/test", nil))
	assert.Empty(t, recorder.Header().Get("X-Amzn-Requestid"), "the ID of an earlier channel is not shown")
}

// A long continuation with a different model, sensitive tool declarations,
// multiple beta lines and a signed block must reach the same endpoint unedited.
func TestStrictClaudeContinuation(t *testing.T) {
	withErrorPassthrough(t)
	service.InitHttpClient()
	const id = "9a95aa51-7349-4fc2-b838-297c50bdc927"
	const rejection = "InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: " + id + ", ValidationException: prefix mismatch"
	const pair = `{"role":"user","content":"q"},{"role":"assistant","content":"a"},`
	const tail = `{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"fixture.opaque"}]},{"role":"user","content":"continue"}`
	const body = `{"model":"claude-opus-5-5", "max_tokens":64,"metadata":{"user_id":"fixture"},"tools":[{"name":"bash","type":"bash_20250124"}],"thinking":{"type":"adaptive","display":"omitted","block_binding":{"prefix_mismatch_behavior":"error"}},"context_management":{"edits":[{"type":"compact_20260112"}]},"messages":[`
	wire := body + strings.Repeat(pair, 437) + tail + "]}"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.True(t, wire == string(got), "signed history changed")
		assert.Equal(t, "/v1/messages", r.URL.Path)
		assert.Equal(t, "thinking-binding-controls-2026-08-01,compact-2026-01-12", r.Header.Get("anthropic-beta"))
		assert.Equal(t, "2023-06-01", r.Header.Get("anthropic-version"))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Amzn-Requestid", id)
		w.WriteHeader(400)
		_, _ = fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, rejection)
	}))
	defer upstream.Close()
	engine := privacyRouter(func(c *gin.Context) {
		defer common.CleanupBodyStorage(c)
		common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeAnthropic)
		common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, upstream.URL)
		common.SetContextKey(c, constant.ContextKeyStrictClaude, true)
		common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{PassThroughBodyEnabled: true})
		common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{ClaudeUpstreamRejections: true, ClaudeRequiredFields: true, ClaudeSignatureCheck: true, ClaudeSystemBinding: true, ClaudeClientVersionCheck: true})
		common.SetContextKey(c, constant.ContextKeyOriginalModel, "claude-opus-5-5")
		request, err := helper.GetAndValidateRequest(c, types.RelayFormatClaude)
		require.NoError(t, err)
		apiErr := relay.ClaudeHelper(c, relaycommon.GenRelayInfoClaude(c, request))
		require.NotNil(t, apiErr)
		c.JSON(apiErr.StatusCode, gin.H{"type": "error", "error": gin.H{"type": "invalid_request_error", "message": apiErr.Error()}})
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(wire))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("User-Agent", "claude-code/fixture")
	req.Header.Add("anthropic-beta", "thinking-binding-controls-2026-08-01")
	req.Header.Add("anthropic-beta", "compact-2026-01-12")
	engine.ServeHTTP(rec, req)
	require.Equal(t, 400, rec.Code)
	assert.Equal(t, id, rec.Header().Get("X-Amzn-Requestid"))
	assert.Equal(t, "prefix mismatch", gjson.Get(rec.Body.String(), "error.message").String())
	rec = httptest.NewRecorder()
	old := httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(wire))
	old.Header = req.Header.Clone()
	old.Header.Set("User-Agent", "claude-cli/2.1.199")
	engine.ServeHTTP(rec, old)
	require.Equal(t, 400, rec.Code)
	assert.Contains(t, rec.Body.String(), "claude_client_version_unsupported")
	assert.Empty(t, rec.Header().Get("X-Amzn-Requestid"))
}

func TestStrictClaudeReply(t *testing.T) {
	previousTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = previousTimeout })
	service.InitHttpClient()
	const id = "9a95aa51-7349-4fc2-b838-297c50bdc927"
	const answer = `{"id":"msg_original","type":"message","role":"assistant","model":"claude-opus-5","content":[{"type":"thinking","thinking":"t","signature":"fixture.opaque"}],"stop_reason":"end_turn","usage":{"input_tokens":17,"output_tokens":3,"cache_read_input_tokens":42},"input_transformations":[{"type":"sample"}]}`
	const stream = "event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_original","model":"claude-opus-5","usage":{"input_tokens":17,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"fixture.opaque"}}` + "\n\n" +
		"event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}` + "\n\n" +
		"event: message_stop\ndata: " + `{"type":"message_stop"}` + "\n\n"
	for _, tc := range []struct {
		name, header, want string
		sse                bool
	}{
		{"json", id, id, false}, {"sse", id, id, true}, {"absent", "", "", false}, {"invalid", "private-provider", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.header != "" {
					w.Header().Set("X-Amzn-Requestid", tc.header)
				}
				w.Header().Set("X-Provider", "private")
				if tc.sse {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, stream)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, answer)
			}))
			defer srv.Close()
			engine := privacyRouter(func(c *gin.Context) {
				common.SetContextKey(c, constant.ContextKeyStrictClaude, true)
				info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, IsStream: tc.sse, DisablePing: true, StartTime: time.Now(),
					ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeAnthropic, ChannelBaseUrl: srv.URL, UpstreamModelName: "claude-opus-5"}}
				info.ChannelSetting.PassThroughBodyEnabled = true
				info.ChannelOtherSettings.ClaudeUpstreamRejections = true
				adaptor := &claude.Adaptor{}
				resp, err := adaptor.DoRequest(c, info, strings.NewReader("{}"))
				require.NoError(t, err)
				usage, apiErr := adaptor.DoResponse(c, resp.(*http.Response), info)
				require.Nil(t, apiErr)
				assert.Equal(t, 3, usage.(*dto.Usage).CompletionTokens)
			})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/test", nil)
			req.Header.Set("X-Amzn-Requestid", id)
			engine.ServeHTTP(rec, req)
			require.Equal(t, 200, rec.Code)
			assert.Equal(t, tc.want, rec.Header().Get("X-Amzn-Requestid"))
			assert.Empty(t, rec.Header().Get("X-Provider"))
			assert.Equal(t, "local-request", rec.Header().Get(common.RequestIdKey))
			if !tc.sse {
				assert.JSONEq(t, answer, rec.Body.String())
				return
			}
			for _, fragment := range []string{`"id":"msg_original"`, `"signature":"fixture.opaque"`, `"usage":{"output_tokens":3}`, `"type":"message_stop"`} {
				assert.Contains(t, rec.Body.String(), fragment)
			}
		})
	}
}

func TestStrictClaudeMismatchedFormat(t *testing.T) {
	service.InitHttpClient()
	for _, stream := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if stream {
				w.Header().Set("Content-Type", "application/json")
			} else {
				w.Header().Set("Content-Type", "text/event-stream")
			}
			w.WriteHeader(200)
		}))
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		common.SetContextKey(c, constant.ContextKeyStrictClaude, true)
		info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, IsStream: stream, DisablePing: true,
			ChannelMeta: &relaycommon.ChannelMeta{ChannelBaseUrl: srv.URL}}
		info.ChannelSetting.PassThroughBodyEnabled = true
		_, err := (&claude.Adaptor{}).DoRequest(c, info, strings.NewReader("{}"))
		srv.Close()
		require.ErrorContains(t, err, "unexpected Claude upstream response format")
	}
}

func TestStrictClaudeCountNoFallback(t *testing.T) {
	service.InitHttpClient()
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"upstream", `{"input_tokens":123}`, 200}, {"redirect", "", 502}, {"missing", `{}`, 502}, {"overload", "", 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/v1/messages/count_tokens", r.URL.Path)
				assert.Equal(t, "first,second", r.Header.Get("anthropic-beta"))
				if tc.name == "overload" {
					w.WriteHeader(429)
					return
				}
				if tc.name == "redirect" {
					http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
					return
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer upstream.Close()
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			defer common.CleanupBodyStorage(c)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"claude-opus-5","messages":[{"role":"user","content":"count me"}]}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("anthropic-version", "2023-06-01")
			c.Request.Header.Add("anthropic-beta", "first")
			c.Request.Header.Add("anthropic-beta", "second")
			common.SetContextKey(c, constant.ContextKeyOriginalModel, "claude-opus-5")
			common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, upstream.URL)
			common.SetContextKey(c, constant.ContextKeyChannelKey, "fixture")
			common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeAnthropic)
			common.SetContextKey(c, constant.ContextKeyStrictClaude, true)
			controller.CountClaudeTokens(c)
			require.Equal(t, tc.status, rec.Code)
			if tc.status == 200 {
				assert.JSONEq(t, tc.body, rec.Body.String())
			}
		})
	}
}

func TestStrictClaudeCountGuards(t *testing.T) {
	for _, tc := range []struct{ name, ua, extra, want string }{
		{"client version", "claude-cli/2.1.199", "", "claude_client_version_unsupported"},
		{"context beta", "claude-cli/2.1.300", `,"context_management":{"edits":[{"type":"compact_20260112"}]}`, "context_management requires"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			defer common.CleanupBodyStorage(c)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hi"}]`+tc.extra+"}"))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("anthropic-version", "2023-06-01")
			c.Request.Header.Set("User-Agent", tc.ua)
			common.SetContextKey(c, constant.ContextKeyOriginalModel, "claude-opus-5-5")
			common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeAnthropic)
			common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{ClaudeClientVersionCheck: true})
			common.SetContextKey(c, constant.ContextKeyStrictClaude, true)
			controller.CountClaudeTokens(c)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Contains(t, rec.Body.String(), tc.want)
		})
	}
}
