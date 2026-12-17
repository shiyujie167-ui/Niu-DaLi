package claude

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/tokenkit"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func commonPointer[T any](value T) *T {
	return &value
}

func TestClaudeStreamFinalUsageEstimatesOnlyUncountedUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, startUsage, deltaUsage, stopReason string // no deltaUsage: the stream broke before message_delta
		streamText                               bool
		wantInput, wantOutput                    int
		wantLocalCount                           bool
	}{
		{name: "cache-only refusal keeps zeros", startUsage: `{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":20000,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":20000}}`, deltaUsage: `{"output_tokens":0}`, stopReason: "refusal"},
		{name: "broken stream keeps cache-only input", startUsage: `{"input_tokens":0,"output_tokens":1,"cache_read_input_tokens":50000}`, streamText: true, wantOutput: 2, wantLocalCount: true},
		{name: "zeros after streamed text are estimated", startUsage: `{"input_tokens":0,"output_tokens":0}`, deltaUsage: `{"output_tokens":0}`, stopReason: "end_turn", streamText: true, wantInput: 1200, wantOutput: 2, wantLocalCount: true},
		{name: "zero delta input keeps start input", startUsage: `{"input_tokens":1000,"output_tokens":1}`, deltaUsage: `{"input_tokens":0,"output_tokens":50}`, stopReason: "end_turn", streamText: true, wantInput: 1000, wantOutput: 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-4-8"}}
			info.SetEstimatePromptTokens(1200)
			state := &ClaudeResponseInfo{Usage: &dto.Usage{}}
			start := fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-4-8","usage":%s}}`, tc.startUsage)
			require.Nil(t, HandleStreamResponseData(c, info, state, start))
			if tc.streamText {
				require.Nil(t, HandleStreamResponseData(c, info, state, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`))
			}
			if tc.deltaUsage != "" {
				delta := fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":%s}`, tc.stopReason, tc.deltaUsage)
				require.Nil(t, HandleStreamResponseData(c, info, state, delta))
				require.Nil(t, HandleStreamResponseData(c, info, state, `{"type":"message_stop"}`))
			}
			HandleStreamFinalResponse(c, info, state)
			assert.Equal(t, tc.wantInput, state.Usage.PromptTokens)
			assert.Equal(t, tc.wantOutput, state.Usage.CompletionTokens)
			assert.Equal(t, tc.wantLocalCount, common.GetContextKeyBool(c, constant.ContextKeyLocalCountTokens))
			canonical, ok := state.Usage.BillingUsage.CanonicalUsage()
			require.True(t, ok)
			assert.Equal(t, tc.wantInput, canonical.PromptTokens, "settlement must bill the same input")
			assert.Equal(t, tc.wantOutput, canonical.CompletionTokens)
		})
	}
}

// A compaction request reports zero top-level tokens: its cost is in
// usage.iterations, and some upstreams leave that out too. It must be billed
// either way, and the client must get the upstream's body unchanged.
func TestClaudeCompactionRequestIsBilled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const block = `{"type":"compaction","content":"hello","signature":"sig"}`
	for _, tc := range []struct {
		name, content, usage             string
		wantInput, wantOutput, wantCache int
	}{
		{"iterations", block, `{"input_tokens":0,"output_tokens":0,"iterations":[{"type":"compaction","input_tokens":144,"output_tokens":276,"cache_read_input_tokens":50}]}`, 144, 276, 50},
		{"no iterations", block, `{"input_tokens":0,"output_tokens":0}`, 1200, 2, 0},
		{"reported reply is not counted twice", block, `{"input_tokens":10,"output_tokens":5,"iterations":[{"type":"message","input_tokens":10,"output_tokens":5}]}`, 10, 5, 0},
		{"no summary, but the call is billed", "", `{"input_tokens":0,"output_tokens":0,"iterations":[{"type":"compaction","input_tokens":144,"output_tokens":7}]}`, 144, 7, 0},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream %t", tc.name, stream), func(t *testing.T) {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-5-5"}}
				info.SetEstimatePromptTokens(1200)
				state := &ClaudeResponseInfo{Usage: &dto.Usage{}}
				if stream {
					require.Nil(t, HandleStreamResponseData(c, info, state, `{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":0,"output_tokens":0}}}`))
					if tc.content != "" {
						require.Nil(t, HandleStreamResponseData(c, info, state, `{"type":"content_block_start","index":0,"content_block":`+tc.content+`}`))
					}
					delta := `{"type":"message_delta","delta":{"stop_reason":"compaction"},"usage":` + tc.usage + `}`
					require.Nil(t, HandleStreamResponseData(c, info, state, delta))
					HandleStreamFinalResponse(c, info, state)
					assert.Contains(t, w.Body.String(), "data: "+delta+"\n")
				} else {
					body := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[` + tc.content + `],"stop_reason":"compaction","usage":` + tc.usage + `}`
					require.Nil(t, HandleClaudeResponseData(c, info, state, &http.Response{StatusCode: http.StatusOK}, []byte(body)))
					assert.Equal(t, body, w.Body.String())
				}
				canonical, ok := state.Usage.BillingUsage.CanonicalUsage()
				require.True(t, ok)
				for _, usage := range []*dto.Usage{state.Usage, canonical} {
					assert.Equal(t, tc.wantInput, usage.PromptTokens)
					assert.Equal(t, tc.wantOutput, usage.CompletionTokens)
					assert.Equal(t, tc.wantCache, usage.PromptTokensDetails.CachedTokens)
				}
			})
		}
	}
}

// A final usage delta is not a message_stop. Even a generic [DONE] can end
// the scanner before a native Claude response reaches its terminal event.
func TestClaudeRequestPolicyRequiresMessageStop(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previous := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = previous })

	const events = `data: {"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":9,"output_tokens":1}}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}

`
	for _, tc := range []struct {
		name, tail string
		complete   bool
	}{
		{"message_stop", "data: {\"type\":\"message_stop\"}\n\n", true},
		{"message_stop followed by done", "data: {\"type\":\"message_stop\"}\n\ndata: [DONE]\n\n", true},
		{"bare EOF", "", false},
		{"generic done", "data: [DONE]\n\n", false},
		{"bare done", "[DONE]\n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{
				RelayFormat: types.RelayFormatClaude,
				IsStream:    true,
				DisablePing: true,
				ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-5-5"},
			}
			resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(events + tc.tail))}
			usage, apiErr := ClaudeStreamHandler(c, resp, info)
			require.Nil(t, apiErr)
			require.NotNil(t, usage)
			assert.Equal(t, 7, usage.CompletionTokens)
			assert.Contains(t, w.Body.String(), `"text":"hello"`)
			assert.Equal(t, tc.complete, strings.Contains(w.Body.String(), `"type":"message_stop"`))

			// The log captures the decision before the controller records it again.
			log := service.GenerateTextOtherInfo(c, info, 1, 1, 1, 0, 0, 0, 1).Snapshot()
			service.MarkRequestPolicySuccess(c, info.StreamStatus)
			state := service.RequestPolicy(c)
			assert.Equal(t, tc.complete, state.Successful)
			require.Len(t, state.Events(), 1)
			admin, ok := log["admin_info"].(map[string]any)
			require.True(t, ok)
			policy, ok := admin["request_policy"].([]service.PolicyEvent)
			require.True(t, ok)
			require.Len(t, policy, 1)
			status, ok := log["stream_status"].(map[string]any)
			require.True(t, ok)
			if tc.complete {
				assert.Equal(t, "success", policy[0].Decision.Action)
				assert.Equal(t, "ok", status["status"])
				assert.Equal(t, "completed", status["response_status"])
			} else {
				assert.Equal(t, "stop", policy[0].Decision.Action)
				assert.Equal(t, "stream_not_successful", policy[0].Decision.Reason)
				assert.Equal(t, "error", status["status"])
				assert.Equal(t, "incomplete", status["response_status"])
			}
		})
	}
}

// An upstream may keep its body open after message_stop. The relay must end
// the client response there, or a client that hangs up after message_stop is
// logged as an interrupted stream.
func TestClaudeStreamHandlerEndsAtMessageStop(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	pr, pw := io.Pipe()
	t.Cleanup(func() {
		_ = pr.Close()
		_ = pw.Close()
	})
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	info := &relaycommon.RelayInfo{
		RelayFormat: types.RelayFormatClaude,
		DisablePing: true,
		ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-5-5"},
	}

	var usage *dto.Usage
	var apiErr *types.NewAPIError
	done := make(chan struct{})
	go func() {
		usage, apiErr = ClaudeStreamHandler(c, &http.Response{Body: pr}, info)
		close(done)
	}()

	_, err := fmt.Fprint(pw,
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n"+
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n"+
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	require.NoError(t, err)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler waited for the upstream to close after message_stop")
	}

	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	assert.Equal(t, 10, usage.PromptTokens)
	assert.Equal(t, 5, usage.CompletionTokens)
	assert.Equal(t, relaycommon.StreamEndReasonDone, info.StreamStatus.EndReason)
	assert.Equal(t, string(relaycommon.ResponseOutcomeCompleted), info.StreamStatus.ResponseOutcome())
	assert.Contains(t, recorder.Body.String(), `"type":"message_stop"`)

	// An account pool that cannot end its own stream logs the request as failed.
	_, err = fmt.Fprint(pw, "\n")
	require.NoError(t, err, "the upstream was cut off before it ended its stream")
}

// Only a finished stream may keep its upstream for a while. Anything else must
// stop it at once, or it keeps generating tokens that nobody reads.
func TestClaudeStreamBodyClosesUpstream(t *testing.T) {
	for _, tc := range []struct {
		name     string
		finished bool
		after    time.Duration
	}{
		{name: "client hangs up midway"},
		{name: "upstream holds a finished stream open", finished: true, after: streamEndGrace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pr, pw := io.Pipe()
				reader, _ := io.Pipe()
				body := &streamBody{PipeReader: reader, upstream: pr}
				body.finished.Store(tc.finished)
				require.NoError(t, body.Close())

				time.Sleep(tc.after)
				synctest.Wait()
				_, err := fmt.Fprint(pw, "\n")
				require.ErrorIs(t, err, io.ErrClosedPipe)
			})
		})
	}
}

type flushClock struct {
	*httptest.ResponseRecorder
	start   time.Time
	flushes []time.Duration
}

func (w *flushClock) Flush() {
	w.flushes = append(w.flushes, time.Since(w.start))
	w.ResponseRecorder.Flush()
}

// An upstream that sends a burst of events must not reach the client as one
// burst on a channel that sets a gap between events.
func TestClaudeStreamHandlerSpacesEvents(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	const burst = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	// The same burst with its text split over three deltas of one block.
	split := strings.Replace(burst, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"he\"}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"l\"}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"lo\"}}\n\n", 1)
	require.NotEqual(t, burst, split)
	for _, tc := range []struct {
		name  string
		body  string
		gapMs int
		want  []time.Duration
	}{
		{name: "no gap by default", body: split, want: []time.Duration{0, 0, 0, 0, 0, 0}},
		{name: "gap between events", body: burst, gapMs: 20, want: []time.Duration{0, 20 * time.Millisecond, 40 * time.Millisecond, 60 * time.Millisecond}},
		{name: "deltas inside the gap leave as one event", body: split, gapMs: 20, want: []time.Duration{0, 20 * time.Millisecond, 40 * time.Millisecond, 60 * time.Millisecond}},
		{name: "gap is capped", body: burst, gapMs: 60000, want: []time.Duration{0, 200 * time.Millisecond, 400 * time.Millisecond, 600 * time.Millisecond}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				writer := &flushClock{ResponseRecorder: httptest.NewRecorder(), start: time.Now()}
				c, _ := gin.CreateTestContext(writer)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				info := &relaycommon.RelayInfo{
					RelayFormat: types.RelayFormatClaude,
					DisablePing: true,
					ChannelMeta: &relaycommon.ChannelMeta{
						UpstreamModelName:    "claude-opus-5-5",
						ChannelOtherSettings: dto.ChannelOtherSettings{ClaudeStreamEventGapMs: tc.gapMs},
					},
				}

				_, apiErr := ClaudeStreamHandler(c, &http.Response{Body: io.NopCloser(strings.NewReader(tc.body))}, info)
				require.Nil(t, apiErr)
				assert.Equal(t, tc.want, writer.flushes)
				var text strings.Builder
				for line := range strings.SplitSeq(writer.Body.String(), "\n") {
					text.WriteString(gjson.Get(strings.TrimPrefix(line, "data: "), "delta.text").String())
				}
				assert.Equal(t, "hello", text.String())
			})
		})
	}
}

// A retry writes into the same client response, so it is only allowed while the
// client has not received any event of the failed attempt.
func TestClaudeStreamErrorRetriesOnlyBeforeFirstEvent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	const upstreamError = "data: {\"type\":\"error\",\"error\":{\"type\":\"stream_protocol_error\",\"message\":\"upstream stream ended\"}}\n\n"
	for _, tc := range []struct {
		name, body, wantAction string
	}{
		{name: "error is the first event", body: upstreamError, wantAction: "retry"},
		{name: "error follows message_start", body: "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n" + upstreamError, wantAction: "stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{
				RelayFormat: types.RelayFormatClaude,
				DisablePing: true,
				ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-5-5"},
			}

			_, apiErr := ClaudeStreamHandler(c, &http.Response{Body: io.NopCloser(strings.NewReader(tc.body))}, info)
			require.NotNil(t, apiErr)
			assert.Equal(t, tc.wantAction, service.DecideRelayRetry(c, apiErr, 1).Action)
		})
	}
}

// A channel param override can make the upstream stream for a client that asked
// for JSON. The client must get, and be billed for, the non-streaming reply.
func TestNonStreamClientGetsJSONFromStreamingUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	const change = `"input_transformations":[{"type":"thinking_dropped","path":"messages.1.content.0","reason":"prefix_binding_mismatch"}]`
	for _, tc := range []struct{ name, first, last string }{
		{"start report", change, `"input_transformations":[]`},
		{"empty nested delta", change, `"input_transformations":[]`},
		{"final report", `"input_transformations":[]`, change},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := "data: " + `{"type":"message_start","message":{"id":"test","type":"message","content":[]},` + tc.first + "}\n\n" +
				"data: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1},` + tc.last + "}\n\n" +
				"data: {\"type\":\"message_stop\"}\n\n"
			if tc.name == "empty nested delta" {
				events = strings.Replace(events, `"delta":{`, `"delta":{"input_transformations":[],`, 1)
			}
			resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(events))}
			require.NoError(t, bufferClaudeStream(resp))
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Contains(t, string(body), change)
		})
	}

	const start = `data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"cache_read_input_tokens":70,"cache_creation_input_tokens":30,"output_tokens":1,"service_tier":"standard"}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}

data: {"type":"ping"}

data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me "}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"see"}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2ln"}}

data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"你好 <b>\n"}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"\"bye\""}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"citations_delta","citation":{"type":"char_location","cited_text":"x"}}}

data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"get","input":{},"caller":{"type":"direct"}}}

data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"id\":90071992"}}

data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"54740993}"}}

data: {"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"toolu_2","name":"get","input":{}}}

data: {"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{\"cut\":"}}

data: {"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null},"usage":{"output_tokens":42,"cache_read_input_tokens":null}}

`
	const stop = "data: {\"type\":\"message_stop\"}\n\n"

	for _, tc := range []struct {
		name         string
		upstream     string
		wantBody     string
		wantDoErr    string
		wantReplyErr string
	}{
		{
			name:     "complete",
			upstream: start + stop,
			wantBody: `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"thinking","thinking":"Let me see","signature":"c2ln"},{"type":"text","text":"你好 <b>\n\"bye\"","citations":[{"type":"char_location","cited_text":"x"}]},{"type":"tool_use","id":"toolu_1","name":"get","input":{"id":9007199254740993},"caller":{"type":"direct"}},{"type":"tool_use","id":"toolu_2","name":"get","input":{}}],"stop_reason":"max_tokens","stop_sequence":null,"usage":{"input_tokens":10,"cache_read_input_tokens":70,"cache_creation_input_tokens":30,"output_tokens":42,"service_tier":"standard","cache_creation":{"ephemeral_5m_input_tokens":30}}}`,
		},
		{
			name:         "upstream error event",
			upstream:     start + `data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}` + "\n\n",
			wantReplyErr: "Overloaded",
		},
		{
			name:      "cut off",
			upstream:  start,
			wantDoErr: "upstream stream ended before message_stop",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				_, _ = io.WriteString(w, tc.upstream)
			}))
			t.Cleanup(server.Close)

			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("{}"))
			info := &relaycommon.RelayInfo{
				RelayFormat: types.RelayFormatClaude,
				ChannelMeta: &relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, UpstreamModelName: "claude-opus-5-5"},
			}
			adaptor := &Adaptor{}
			resp, err := adaptor.DoRequest(c, info, strings.NewReader("{}"))
			if tc.wantDoErr != "" {
				require.ErrorContains(t, err, tc.wantDoErr)
				return
			}
			require.NoError(t, err)
			usage, apiErr := adaptor.DoResponse(c, resp.(*http.Response), info)
			if tc.wantReplyErr != "" {
				require.NotNil(t, apiErr)
				assert.Equal(t, http.StatusInternalServerError, apiErr.StatusCode)
				assert.Contains(t, apiErr.Error(), tc.wantReplyErr)
				assert.Empty(t, recorder.Body.String())
				return
			}
			require.Nil(t, apiErr)
			assert.Equal(t, "application/json", recorder.Header().Get("Content-Type"))
			assert.JSONEq(t, tc.wantBody, recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), "9007199254740993", "tool input must keep its exact digits")

			billed, ok := usage.(*dto.Usage)
			require.True(t, ok)
			canonical, ok := billed.BillingUsage.CanonicalUsage()
			require.True(t, ok)
			assert.Equal(t, 42, canonical.CompletionTokens)
			assert.Equal(t, 70, billed.PromptTokensDetails.CachedTokens)
			assert.Equal(t, 30, billed.PromptTokensDetails.CachedCreationTokens)
			assert.Equal(t, 10, billed.PromptTokens)
		})
	}
}

func TestResponseOpenAI2ClaudeToolUseInputIsObject(t *testing.T) {
	tests := []struct {
		name string
		args string
		want map[string]any
	}{
		{name: "object", args: `{"q":"x"}`, want: map[string]any{"q": "x"}},
		{name: "empty", args: "", want: map[string]any{}},
		{name: "invalid", args: "{", want: map[string]any{}},
		{name: "null", args: "null", want: map[string]any{}},
		{name: "array", args: `["x"]`, want: map[string]any{}},
		{name: "string", args: `"x"`, want: map[string]any{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := dto.Message{Role: "assistant"}
			msg.SetToolCalls([]dto.ToolCallRequest{
				{
					ID:   "call_1",
					Type: "function",
					Function: dto.FunctionRequest{
						Name:      "lookup",
						Arguments: tt.args,
					},
				},
			})
			resp := relayconvert.ResponseOpenAI2Claude(&dto.OpenAITextResponse{
				Id:    "chatcmpl_1",
				Model: "gpt-test",
				Choices: []dto.OpenAITextResponseChoice{
					{Message: msg, FinishReason: "tool_calls"},
				},
			}, nil)

			require.Len(t, resp.Content, 1)
			assert.Equal(t, "tool_use", resp.Content[0].Type)
			encoded, err := common.Marshal(resp.Content[0].Input)
			require.NoError(t, err)
			want, err := common.Marshal(tt.want)
			require.NoError(t, err)
			assert.Equal(t, string(want), string(encoded))
		})
	}
}

func TestFormatClaudeResponseInfo_MessageStart(t *testing.T) {
	claudeInfo := &ClaudeResponseInfo{
		Usage: &dto.Usage{},
	}
	claudeResponse := &dto.ClaudeResponse{
		Type: "message_start",
		Message: &dto.ClaudeMediaMessage{
			Id:    "msg_123",
			Model: "claude-3-5-sonnet",
			Usage: &dto.ClaudeUsage{
				InputTokens:              100,
				OutputTokens:             1,
				CacheCreationInputTokens: 50,
				CacheReadInputTokens:     30,
			},
		},
	}

	ok := FormatClaudeResponseInfo(claudeResponse, nil, claudeInfo)
	if !ok {
		t.Fatal("expected true")
	}
	if claudeInfo.Usage.PromptTokens != 100 {
		t.Errorf("PromptTokens = %d, want 100", claudeInfo.Usage.PromptTokens)
	}
	if claudeInfo.Usage.PromptTokensDetails.CachedTokens != 30 {
		t.Errorf("CachedTokens = %d, want 30", claudeInfo.Usage.PromptTokensDetails.CachedTokens)
	}
	if claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens != 50 {
		t.Errorf("CachedCreationTokens = %d, want 50", claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens)
	}
	if claudeInfo.ResponseId != "msg_123" {
		t.Errorf("ResponseId = %s, want msg_123", claudeInfo.ResponseId)
	}
	if claudeInfo.Model != "claude-3-5-sonnet" {
		t.Errorf("Model = %s, want claude-3-5-sonnet", claudeInfo.Model)
	}
}

func TestFormatClaudeResponseInfo_MessageDelta_FullUsage(t *testing.T) {
	// message_start 先积累 usage
	claudeInfo := &ClaudeResponseInfo{
		Usage: &dto.Usage{
			PromptTokens: 100,
			PromptTokensDetails: dto.InputTokenDetails{
				CachedTokens:         30,
				CachedCreationTokens: 50,
			},
			CompletionTokens: 1,
		},
	}

	// message_delta 带完整 usage（原生 Anthropic 场景）
	claudeResponse := &dto.ClaudeResponse{
		Type: "message_delta",
		Usage: &dto.ClaudeUsage{
			InputTokens:              100,
			OutputTokens:             200,
			CacheCreationInputTokens: 50,
			CacheReadInputTokens:     30,
		},
	}

	ok := FormatClaudeResponseInfo(claudeResponse, nil, claudeInfo)
	if !ok {
		t.Fatal("expected true")
	}
	if claudeInfo.Usage.PromptTokens != 100 {
		t.Errorf("PromptTokens = %d, want 100", claudeInfo.Usage.PromptTokens)
	}
	if claudeInfo.Usage.CompletionTokens != 200 {
		t.Errorf("CompletionTokens = %d, want 200", claudeInfo.Usage.CompletionTokens)
	}
	if claudeInfo.Usage.TotalTokens != 300 {
		t.Errorf("TotalTokens = %d, want 300", claudeInfo.Usage.TotalTokens)
	}
	if !claudeInfo.Done {
		t.Error("expected Done = true")
	}
}

func TestFormatClaudeResponseInfo_MessageDelta_OnlyOutputTokens(t *testing.T) {
	// 模拟 Bedrock: message_start 已积累 usage
	claudeInfo := &ClaudeResponseInfo{
		Usage: &dto.Usage{
			PromptTokens: 100,
			PromptTokensDetails: dto.InputTokenDetails{
				CachedTokens:         30,
				CachedCreationTokens: 50,
			},
			CompletionTokens:            1,
			ClaudeCacheCreation5mTokens: 10,
			ClaudeCacheCreation1hTokens: 20,
		},
	}

	// Bedrock 的 message_delta 只有 output_tokens，缺少 input_tokens 和 cache 字段
	claudeResponse := &dto.ClaudeResponse{
		Type: "message_delta",
		Usage: &dto.ClaudeUsage{
			OutputTokens: 200,
			// InputTokens, CacheCreationInputTokens, CacheReadInputTokens 都是 0
		},
	}

	ok := FormatClaudeResponseInfo(claudeResponse, nil, claudeInfo)
	if !ok {
		t.Fatal("expected true")
	}
	// PromptTokens 应保持 message_start 的值（因为 message_delta 的 InputTokens=0，不更新）
	if claudeInfo.Usage.PromptTokens != 100 {
		t.Errorf("PromptTokens = %d, want 100", claudeInfo.Usage.PromptTokens)
	}
	if claudeInfo.Usage.CompletionTokens != 200 {
		t.Errorf("CompletionTokens = %d, want 200", claudeInfo.Usage.CompletionTokens)
	}
	if claudeInfo.Usage.TotalTokens != 300 {
		t.Errorf("TotalTokens = %d, want 300", claudeInfo.Usage.TotalTokens)
	}
	// cache 字段应保持 message_start 的值
	if claudeInfo.Usage.PromptTokensDetails.CachedTokens != 30 {
		t.Errorf("CachedTokens = %d, want 30", claudeInfo.Usage.PromptTokensDetails.CachedTokens)
	}
	if claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens != 50 {
		t.Errorf("CachedCreationTokens = %d, want 50", claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens)
	}
	if claudeInfo.Usage.ClaudeCacheCreation5mTokens != 10 {
		t.Errorf("ClaudeCacheCreation5mTokens = %d, want 10", claudeInfo.Usage.ClaudeCacheCreation5mTokens)
	}
	if claudeInfo.Usage.ClaudeCacheCreation1hTokens != 20 {
		t.Errorf("ClaudeCacheCreation1hTokens = %d, want 20", claudeInfo.Usage.ClaudeCacheCreation1hTokens)
	}
	if !claudeInfo.Done {
		t.Error("expected Done = true")
	}
}

func TestFormatClaudeResponseInfo_NilClaudeInfo(t *testing.T) {
	claudeResponse := &dto.ClaudeResponse{Type: "message_start"}
	ok := FormatClaudeResponseInfo(claudeResponse, nil, nil)
	if ok {
		t.Error("expected false for nil claudeInfo")
	}
}

// ResponseText feeds the output-token estimate when upstream usage is missing,
// so every generated delta kind must reach it, including tool input JSON.
func TestFormatClaudeResponseInfo_ContentBlockDelta(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delta dto.ClaudeMediaMessage
	}{
		{name: "text", delta: dto.ClaudeMediaMessage{Type: "text_delta", Text: common.GetPointer("hello")}},
		{name: "tool input", delta: dto.ClaudeMediaMessage{Type: "input_json_delta", PartialJson: common.GetPointer(`{"path":"a.go"}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claudeInfo := &ClaudeResponseInfo{Usage: &dto.Usage{}}
			ok := FormatClaudeResponseInfo(&dto.ClaudeResponse{Type: "content_block_delta", Delta: &tc.delta}, nil, claudeInfo)
			require.True(t, ok)
			want := tc.delta.Text
			if want == nil {
				want = tc.delta.PartialJson
			}
			assert.Equal(t, *want, claudeInfo.ResponseText.String())
		})
	}
}

// A stream cut off during an agent tool call must still estimate the call's
// output tokens when the final usage never arrives.
func TestClaudeStreamFallbackCountsInterruptedToolUse(t *testing.T) {
	claudeInfo := &ClaudeResponseInfo{Usage: &dto.Usage{}}
	events := []*dto.ClaudeResponse{
		{Type: "content_block_start", ContentBlock: &dto.ClaudeMediaMessage{Type: "tool_use", Id: "toolu_1", Name: "read_file"}},
		{Type: "content_block_delta", Delta: &dto.ClaudeMediaMessage{Type: "input_json_delta", PartialJson: commonPointer(`{"path":`)}},
		{Type: "content_block_delta", Delta: &dto.ClaudeMediaMessage{Type: "input_json_delta", PartialJson: commonPointer(`"main.go"}`)}},
	}
	for _, event := range events {
		require.True(t, FormatClaudeResponseInfo(event, nil, claudeInfo))
	}
	require.Equal(t, `read_file{"path":"main.go"}`, claudeInfo.ResponseText.String())

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	info := &relaycommon.RelayInfo{
		RelayFormat: types.RelayFormatClaude,
		ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-sonnet-5"},
	}
	info.SetEstimatePromptTokens(100)
	HandleStreamFinalResponse(c, info, claudeInfo)

	// Text estimate plus the per-tool_use framing the upstream bills.
	assert.Equal(t, tokenkit.Estimate("claude-sonnet-5", `read_file{"path":"main.go"}`)+40, claudeInfo.Usage.CompletionTokens)
	assert.Equal(t, 100, claudeInfo.Usage.PromptTokens)
}

func TestBuildOpenAIStyleUsageFromClaudeUsage(t *testing.T) {
	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 20,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens:         30,
			CachedCreationTokens: 50,
		},
		ClaudeCacheCreation5mTokens: 10,
		ClaudeCacheCreation1hTokens: 20,
		UsageSemantic:               "anthropic",
	}

	openAIUsage := buildOpenAIStyleUsageFromClaudeUsage(usage)

	if openAIUsage.PromptTokens != 180 {
		t.Fatalf("PromptTokens = %d, want 180", openAIUsage.PromptTokens)
	}
	if openAIUsage.InputTokens != 180 {
		t.Fatalf("InputTokens = %d, want 180", openAIUsage.InputTokens)
	}
	if openAIUsage.TotalTokens != 200 {
		t.Fatalf("TotalTokens = %d, want 200", openAIUsage.TotalTokens)
	}
	if openAIUsage.UsageSemantic != "openai" {
		t.Fatalf("UsageSemantic = %s, want openai", openAIUsage.UsageSemantic)
	}
	if openAIUsage.UsageSource != "anthropic" {
		t.Fatalf("UsageSource = %s, want anthropic", openAIUsage.UsageSource)
	}
}

func TestBuildOpenAIStyleUsageFromClaudeUsagePreservesCacheCreationRemainder(t *testing.T) {
	tests := []struct {
		name                    string
		cachedCreationTokens    int
		cacheCreationTokens5m   int
		cacheCreationTokens1h   int
		expectedTotalInputToken int
	}{
		{
			name:                    "prefers aggregate when it includes remainder",
			cachedCreationTokens:    50,
			cacheCreationTokens5m:   10,
			cacheCreationTokens1h:   20,
			expectedTotalInputToken: 180,
		},
		{
			name:                    "falls back to split tokens when aggregate missing",
			cachedCreationTokens:    0,
			cacheCreationTokens5m:   10,
			cacheCreationTokens1h:   20,
			expectedTotalInputToken: 160,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			usage := &dto.Usage{
				PromptTokens:     100,
				CompletionTokens: 20,
				PromptTokensDetails: dto.InputTokenDetails{
					CachedTokens:         30,
					CachedCreationTokens: tt.cachedCreationTokens,
				},
				ClaudeCacheCreation5mTokens: tt.cacheCreationTokens5m,
				ClaudeCacheCreation1hTokens: tt.cacheCreationTokens1h,
				UsageSemantic:               "anthropic",
			}

			openAIUsage := buildOpenAIStyleUsageFromClaudeUsage(usage)

			if openAIUsage.PromptTokens != tt.expectedTotalInputToken {
				t.Fatalf("PromptTokens = %d, want %d", openAIUsage.PromptTokens, tt.expectedTotalInputToken)
			}
			if openAIUsage.InputTokens != tt.expectedTotalInputToken {
				t.Fatalf("InputTokens = %d, want %d", openAIUsage.InputTokens, tt.expectedTotalInputToken)
			}
		})
	}
}

func TestBuildOpenAIStyleUsageFromClaudeUsageDefaultsAggregateCacheCreationTo5m(t *testing.T) {
	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 20,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens:         30,
			CachedCreationTokens: 50,
		},
		UsageSemantic: "anthropic",
	}

	openAIUsage := buildOpenAIStyleUsageFromClaudeUsage(usage)

	require.Equal(t, 50, openAIUsage.ClaudeCacheCreation5mTokens)
	require.Equal(t, 0, openAIUsage.ClaudeCacheCreation1hTokens)
}

func applyOpenAIChatReasoningThroughHandlerOrder(t *testing.T, original dto.GeneralOpenAIRequest) (*dto.GeneralOpenAIRequest, *relaycommon.RelayInfo) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	info := &relaycommon.RelayInfo{
		OriginModelName: original.Model,
		Request:         &original,
		ChannelMeta: &relaycommon.ChannelMeta{
			UpstreamModelName: original.Model,
		},
	}
	outbound, err := common.DeepCopy(&original)
	require.NoError(t, err)
	require.NoError(t, helper.ModelMappedHelper(c, info, outbound))
	err = helper.ApplyReasoningModelSuffix(nil, info, outbound)
	require.NoError(t, err)
	return outbound, info
}

func TestOpenAIChatRequestToClaudeMessages_ClaudeOpus48HighUsesAdaptiveThinking(t *testing.T) {
	original := dto.GeneralOpenAIRequest{
		Model:       "claude-opus-4-8-high",
		Temperature: commonPointer(0.7),
		TopP:        commonPointer(0.9),
		TopK:        commonPointer(40),
		Messages: []dto.Message{
			{
				Role:    "user",
				Content: "hello",
			},
		},
	}

	outbound, info := applyOpenAIChatReasoningThroughHandlerOrder(t, original)
	claudeRequest, err := relayconvert.OpenAIChatRequestToClaudeMessages(nil, info, *outbound)
	require.NoError(t, err)
	require.Equal(t, "claude-opus-4-8", claudeRequest.Model)
	require.NotNil(t, claudeRequest.Thinking)
	require.Equal(t, "adaptive", claudeRequest.Thinking.Type)
	require.Equal(t, "summarized", claudeRequest.Thinking.Display)
	require.JSONEq(t, `{"effort":"high"}`, string(claudeRequest.OutputConfig))
	require.Nil(t, claudeRequest.Temperature)
	require.Nil(t, claudeRequest.TopP)
	require.Nil(t, claudeRequest.TopK)
}

func TestOpenAIChatRequestToClaudeMessages_ClaudeOpus48ThinkingUsesAdaptiveHighEffort(t *testing.T) {
	original := dto.GeneralOpenAIRequest{
		Model:       "claude-opus-4-8-thinking",
		Temperature: commonPointer(0.7),
		TopP:        commonPointer(0.9),
		TopK:        commonPointer(40),
		Messages: []dto.Message{
			{
				Role:    "user",
				Content: "hello",
			},
		},
	}

	outbound, info := applyOpenAIChatReasoningThroughHandlerOrder(t, original)
	claudeRequest, err := relayconvert.OpenAIChatRequestToClaudeMessages(nil, info, *outbound)
	require.NoError(t, err)
	require.Equal(t, "claude-opus-4-8", claudeRequest.Model)
	require.NotNil(t, claudeRequest.Thinking)
	require.Equal(t, "adaptive", claudeRequest.Thinking.Type)
	require.Equal(t, "summarized", claudeRequest.Thinking.Display)
	require.JSONEq(t, `{"effort":"high"}`, string(claudeRequest.OutputConfig))
	require.Nil(t, claudeRequest.Temperature)
	require.Nil(t, claudeRequest.TopP)
	require.Nil(t, claudeRequest.TopK)
}

func TestClaudeResponsePassesInputTransformationsThrough(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const transformations = `"input_transformations":[{"type":"thinking_dropped","path":"messages.1.content.0","reason":"prefix_binding_mismatch"}]`
	const fields = `"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5",` +
		`"content":[{"type":"text","text":"hi"},{"type":"tool_use","id":"toolu_1","name":"get","input":{"metadata":{"id":9007199254740993}}}],` +
		`"stop_reason":"tool_use",` + transformations + `,"usage":{"input_tokens":5,"output_tokens":1},"extra":false`
	const metadata = `"metadata":{"route":"internal","project_id":"private"}`
	const message = "{" + fields + "}"
	const routed = "{" + metadata + "," + fields + `,"metad\u0061ta":{"log_id":"private"}}`
	const refusal = `"content":[],"stop_reason":"refusal","stop_details":{"type":"refusal"},"usage":{"input_tokens":0,"output_tokens":0}`
	const failure = `{"detail":"overloaded",` + metadata + "}"
	const errorObject = `{"error":{"message":"overloaded"},` + metadata + "}"

	for _, tc := range []struct {
		name      string
		channelID int
		status    int
		body      string
		want      string
	}{
		{"no routing metadata", 177, http.StatusOK, message, message},
		{"only top-level metadata removed", 177, http.StatusOK, routed, message},
		{"refusal without type", 177, http.StatusOK, "{" + metadata + "," + refusal + "}", "{" + refusal + "}"},
		{"other channel", 178, http.StatusOK, routed, routed},
		{"HTTP failure", 177, http.StatusServiceUnavailable, failure, failure},
		{"error without type", 177, http.StatusOK, errorObject, errorObject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{
				RelayFormat: types.RelayFormatClaude,
				ChannelMeta: &relaycommon.ChannelMeta{ChannelId: tc.channelID, UpstreamModelName: "claude-opus-5-5"},
			}
			require.Nil(t, HandleClaudeResponseData(c, info, &ClaudeResponseInfo{}, &http.Response{StatusCode: tc.status}, []byte(tc.body)))
			assert.Equal(t, tc.status, w.Code)
			assert.Equal(t, tc.want, w.Body.String())
		})
	}

	info := &relaycommon.RelayInfo{
		RelayFormat: types.RelayFormatClaude,
		ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 177, UpstreamModelName: "claude-opus-5-5"},
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	event := `{"type":"message_start",` + metadata + `,"message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],` +
		metadata + "," + transformations + `,"usage":{"input_tokens":5,"output_tokens":1}}}`
	require.Nil(t, HandleStreamResponseData(c, info, &ClaudeResponseInfo{Usage: &dto.Usage{}}, event))
	assert.Contains(t, w.Body.String(), "data: "+event+"\n")
}

func TestClaudeSignatureDedup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	require.NoError(t, i18n.Init())
	cache := miniredis.RunT(t)
	oldClient, oldEnabled, oldTimeout := common.RDB, common.RedisEnabled, constant.StreamingTimeout
	common.RDB = redis.NewClient(&redis.Options{Addr: cache.Addr(), MaxRetries: -1})
	common.RedisEnabled, constant.StreamingTimeout = true, 30
	t.Cleanup(func() {
		_ = common.RDB.Close()
		common.RDB, common.RedisEnabled, constant.StreamingTimeout = oldClient, oldEnabled, oldTimeout
	})

	// The signatures share a prefix: checking individual deltas would reject
	// the fresh stream or miss the duplicate of the original JSON response.
	prefix := strings.Repeat("QWJj", 48)
	message := func(id, suffix string, tokens int) string {
		return fmt.Sprintf(`{"type":"message","id":%q,"role":"assistant","model":"claude-opus-5-5","content":[{"type":"thinking","thinking":"private thought","signature":%q},{"type":"text","text":%q}],"usage":{"input_tokens":4,"output_tokens":%d}}`, id, prefix+suffix, id, tokens)
	}
	events := func(id, suffix string, tokens int) string {
		return fmt.Sprintf(`data: {"type":"message_start","message":{"type":"message","id":%q,"model":"claude-opus-5-5","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":%q}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":%q}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":%q}}

data: {"type":"content_block_stop","index":0}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":%d}}

data: {"type":"message_stop"}

`, id, id, prefix, suffix, tokens)
	}
	type exchange struct {
		name              string
		channel           int
		configured, group string
		replies           []string
		wantOutput        int // zero means a terminal 503 before any response data
	}
	relay := func(t *testing.T, tc exchange) {
		t.Helper()
		stream := strings.HasPrefix(tc.replies[0], "data:")
		request := fmt.Sprintf(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hi"}],"max_tokens":128,"stream":%t}`, stream)
		var attempts atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			data, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.Equal(t, http.MethodPost, r.Method)
			assert.Equal(t, "/v1/messages", r.URL.Path)
			assert.Equal(t, "fixture-key", r.Header.Get("x-api-key"))
			assert.Equal(t, request, string(data))
			i := int(attempts.Add(1)) - 1
			if i >= len(tc.replies) {
				http.Error(w, "unexpected replay", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
			}
			_, _ = io.WriteString(w, tc.replies[i])
		}))
		defer upstream.Close()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(request))
		info := &relaycommon.RelayInfo{
			RelayFormat: types.RelayFormatClaude, UsingGroup: tc.group, IsStream: stream, DisablePing: true,
			ChannelMeta: &relaycommon.ChannelMeta{
				ChannelId: tc.channel, ChannelType: constant.ChannelTypeAnthropic, ChannelBaseUrl: upstream.URL,
				ApiKey: "fixture-key", UpstreamModelName: "claude-opus-5-5",
				ChannelOtherSettings: dto.ChannelOtherSettings{ClaudeSignatureDedupGroup: tc.configured},
			},
		}
		body, closer, err := relaycommon.NewOutboundJSONBody([]byte(request))
		require.NoError(t, err)
		defer closer.Close()
		adaptor := &Adaptor{}
		resp, err := adaptor.DoRequest(c, info, body)
		assert.Equal(t, len(tc.replies), int(attempts.Load()))
		require.Empty(t, recorder.Body.String())
		if tc.wantOutput == 0 {
			var apiErr *types.NewAPIError
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
			assert.True(t, types.IsSkipRetryError(apiErr))
			assert.Equal(t, "stop", service.DecideRelayRetry(c, apiErr, 2).Action)
			assert.Equal(t, i18n.T(c, i18n.MsgRelayTemporarilyUnavailable), apiErr.ToClaudeError().Message)
			return
		}
		require.NoError(t, err)
		result, apiErr := adaptor.DoResponse(c, resp.(*http.Response), info)
		require.Nil(t, apiErr)
		usage := result.(*dto.Usage)
		assert.Equal(t, 4, usage.PromptTokens)
		assert.Equal(t, tc.wantOutput, usage.CompletionTokens)
		billed, ok := usage.BillingUsage.CanonicalUsage()
		require.True(t, ok)
		assert.Equal(t, tc.wantOutput, billed.CompletionTokens)
		got := recorder.Body.String()
		if !stream {
			assert.Equal(t, tc.replies[len(tc.replies)-1], got)
			return
		}
		assert.NotContains(t, got, "discarded")
		assert.NotContains(t, got, `"output_tokens":99`)
		assert.Equal(t, 1, strings.Count(got, "event: message_start"))
		assert.Contains(t, got, `"id":"winner"`)
		var signature strings.Builder
		for line := range strings.SplitSeq(got, "\n") {
			signature.WriteString(gjson.Get(strings.TrimPrefix(line, "data: "), "delta.signature").String())
		}
		assert.Equal(t, prefix+"Q0ND", signature.String())
		assert.Equal(t, 1, strings.Count(got, "event: message_stop"))
		assert.True(t, strings.HasSuffix(strings.TrimSpace(got), `data: {"type":"message_stop"}`))
	}

	first := exchange{"first", 165, "pool", "pool", []string{message("first", "QUFB", 5)}, 5}
	relay(t, first)
	require.NotEmpty(t, cache.Keys())
	assert.NotContains(t, cache.Dump(), prefix[:16])
	assert.NotContains(t, cache.Dump(), "private thought")
	for _, key := range cache.Keys() {
		assert.Equal(t, 24*time.Hour, cache.TTL(key))
	}
	duplicate := message("discarded", "QUFB", 99)
	serverTool := strings.Replace(duplicate, `"content":[`, `"content":[{"type":"server_tool_use","id":"server_1","name":"web_search","input":{}},`, 1)
	duplicateStream := events("discarded", "QUFB", 99)
	mixed := strings.Replace(duplicate, `"content":[`, `"content":[{"type":"thinking","signature":"new-block"},`, 1)
	mcp := strings.Replace(duplicateStream, `data: {"type":"message_delta"`, `data: {"type":"content_block_start","index":1,"content_block":{"type":"mcp_tool_use","id":"mcp_1","name":"run","input":{}}}

data: {"type":"content_block_stop","index":1}

data: {"type":"message_delta"`, 1)
	const plain = `{"type":"message","role":"assistant","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":4,"output_tokens":2}}`
	for _, tc := range []exchange{
		{"duplicate then fresh", 165, "pool", "pool", []string{duplicate, message("winner", "QkJC", 7)}, 7},
		{"second retry", 165, "pool", "pool", []string{duplicate, duplicate, message("winner", "RERE", 6)}, 6},
		{"one duplicate rejects the whole reply", 165, "pool", "pool", []string{mixed, message("winner", "RUVF", 7)}, 7},
		{"exhausted", 165, "pool", "pool", []string{duplicate, duplicate, duplicate}, 0},
		{"no unsigned downgrade", 165, "pool", "pool", []string{duplicate, plain, plain}, 0},
		{"stream exhausted", 165, "pool", "pool", []string{duplicateStream, duplicateStream, duplicateStream}, 0},
		{"truncated stream", 165, "pool", "pool", []string{strings.Split(duplicateStream, `data: {"type":"message_stop"}`)[0]}, 0},
		{"unsigned", 165, "pool", "pool", []string{plain}, 2},
		{"disabled", 165, "", "pool", []string{duplicate}, 99},
		{"other group", 165, "pool", "other", []string{duplicate}, 99},
		{"other channel", 166, "pool", "pool", []string{duplicate}, 99},
		{"stream winner only", 165, "pool", "pool", []string{duplicateStream, events("winner", "Q0ND", 8)}, 8},
		{"server tool not repeated", 165, "pool", "pool", []string{serverTool}, 0},
		{"MCP tool not repeated", 165, "pool", "pool", []string{mcp}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) { relay(t, tc) })
	}
	cache.FastForward(24 * time.Hour)
	relay(t, first)
	t.Run("one concurrent winner", func(t *testing.T) {
		var wg sync.WaitGroup
		var wins atomic.Int32
		for range 12 {
			wg.Go(func() {
				s := replySignatures{values: []string{"concurrent-signature"}}
				ok, err := s.claim(t.Context(), 165)
				assert.NoError(t, err)
				if ok {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		assert.Equal(t, int32(1), wins.Load())
	})
	t.Run("ledger unavailable", func(t *testing.T) {
		common.RedisEnabled = false
		defer func() { common.RedisEnabled = true }()
		relay(t, exchange{"no ledger", 165, "pool", "pool", []string{message("not released", "QUJD", 7)}, 0})
	})
}

func TestClaudeMessageCreatedGroup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const body = `{"type":"message","role":"assistant","id":"msg_1","model":"claude-opus-5-5","content":[],"extra":9007199254740993,"usage":{"input_tokens":4,"output_tokens":1}}`
	const delta = `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"test-signature"}}`
	t.Run("buffered stream uses the same channel setting", func(t *testing.T) {
		oldTimeout := constant.StreamingTimeout
		constant.StreamingTimeout = 30
		t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
		info := &relaycommon.RelayInfo{
			RelayFormat: types.RelayFormatClaude,
			UsingGroup:  "pool",
			StartTime:   time.Unix(1737000000, 0),
			ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeAnthropic},
		}
		require.NoError(t, common.UnmarshalJsonStr(`{"claude_message_created_group":"pool"}`, &info.ChannelOtherSettings))
		events := `data: {"type":"message_start","message":` + body + "}\n\n" +
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}` + "\n\n" +
			`data: {"type":"message_stop"}` + "\n\n"
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(events))}
		require.NoError(t, bufferClaudeStream(resp))
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		_, apiErr := ClaudeHandler(c, resp, info)
		require.Nil(t, apiErr)
		assert.Equal(t, "1737000000", gjson.Get(w.Body.String(), "created").Raw)
		assert.Equal(t, "9007199254740993", gjson.Get(w.Body.String(), "extra").Raw)
	})

	for _, tc := range []struct {
		name, configured, group string
		existing, passThrough   bool
		want                    string
	}{
		{name: "enabled", configured: "pool", group: "pool", want: "1737000000"},
		{name: "off by default", group: "pool"},
		{name: "no group"},
		{name: "other group", configured: "pool", group: "pool-2"},
		{name: "pass through", configured: "pool", group: "pool", passThrough: true},
		{name: "keep provider time", configured: "pool", group: "pool", existing: true, want: "1711111111"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{
				RelayFormat: types.RelayFormatClaude,
				UsingGroup:  tc.group,
				StartTime:   time.Unix(1737000000, 987654321),
				ChannelMeta: &relaycommon.ChannelMeta{
					ChannelType:          constant.ChannelTypeAnthropic,
					UpstreamModelName:    "claude-opus-5-5",
					ChannelSetting:       dto.ChannelSettings{PassThroughBodyEnabled: tc.passThrough},
					ChannelOtherSettings: dto.ChannelOtherSettings{ClaudeMessageCreatedGroup: tc.configured},
				},
			}
			message := body
			if tc.existing {
				message = strings.Replace(message, "{", `{"created":1711111111,`, 1)
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			require.Nil(t, HandleClaudeResponseData(c, info, &ClaudeResponseInfo{}, &http.Response{StatusCode: http.StatusOK}, []byte(message)))
			got := w.Body.String()
			assert.Equal(t, tc.want, gjson.Get(got, "created").Raw)
			assert.Equal(t, gjson.Get(message, "usage").Raw, gjson.Get(got, "usage").Raw)
			assert.Equal(t, "9007199254740993", gjson.Get(got, "extra").Raw)
			if tc.want == "" || tc.existing {
				assert.Equal(t, message, got)
			}

			w = httptest.NewRecorder()
			c, _ = gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info.IsStream = true
			state := &ClaudeResponseInfo{Usage: &dto.Usage{}}
			require.Nil(t, HandleStreamResponseData(c, info, state, `{"type":"message_start","message":`+message+`}`))
			require.Nil(t, HandleStreamResponseData(c, info, state, delta))
			require.Nil(t, HandleStreamResponseData(c, info, state, `{"type":"message_stop"}`))
			assert.Contains(t, w.Body.String(), `data: {"type":"message_start","message":`+got+"}\n")
			assert.Contains(t, w.Body.String(), "data: "+delta+"\n")
			assert.Contains(t, w.Body.String(), "data: {\"type\":\"message_stop\"}\n")
			assert.Equal(t, strings.Count(got, `"created"`), strings.Count(w.Body.String(), `"created"`))
		})
	}
}

func TestClaudeThinkingTokensMapToOpenAIReasoningTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("non-stream", func(t *testing.T) {
		info := &relaycommon.RelayInfo{
			RelayFormat: types.RelayFormatOpenAI,
			ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-5-5"},
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		body := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5",` +
			`"content":[{"type":"thinking","thinking":"short summary","signature":"sig"},{"type":"text","text":"hi"}],` +
			`"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":120,"output_tokens_details":{"thinking_tokens":40}}}`
		claudeInfo := &ClaudeResponseInfo{Usage: &dto.Usage{}}
		require.Nil(t, HandleClaudeResponseData(c, info, claudeInfo, nil, []byte(body)))

		var resp dto.OpenAITextResponse
		require.NoError(t, common.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, 120, resp.Usage.CompletionTokens)
		assert.Equal(t, 40, resp.Usage.CompletionTokenDetails.ReasoningTokens)
	})

	t.Run("stream message_delta", func(t *testing.T) {
		claudeInfo := &ClaudeResponseInfo{Usage: &dto.Usage{PromptTokens: 4, CompletionTokens: 2}}
		ok := FormatClaudeResponseInfo(&dto.ClaudeResponse{
			Type: "message_delta",
			Usage: &dto.ClaudeUsage{
				OutputTokens:        300,
				OutputTokensDetails: &dto.ClaudeOutputTokensDetails{ThinkingTokens: 75},
			},
		}, nil, claudeInfo)
		require.True(t, ok)
		usage := buildOpenAIStyleUsageFromClaudeUsage(claudeInfo.Usage)
		assert.Equal(t, 300, usage.CompletionTokens)
		assert.Equal(t, 75, usage.CompletionTokenDetails.ReasoningTokens)
	})

	t.Run("stream message_delta reported zero replaces, absent keeps", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			details *dto.ClaudeOutputTokensDetails
			want    int
		}{
			{name: "explicit zero", details: &dto.ClaudeOutputTokensDetails{ThinkingTokens: 0}, want: 0},
			{name: "absent", details: nil, want: 40},
		} {
			claudeInfo := &ClaudeResponseInfo{Usage: &dto.Usage{PromptTokens: 4, CompletionTokens: 50}}
			claudeInfo.Usage.CompletionTokenDetails.ReasoningTokens = 40
			require.True(t, FormatClaudeResponseInfo(&dto.ClaudeResponse{
				Type:  "message_delta",
				Usage: &dto.ClaudeUsage{OutputTokens: 120, OutputTokensDetails: tc.details},
			}, nil, claudeInfo))
			assert.Equal(t, tc.want, claudeInfo.Usage.CompletionTokenDetails.ReasoningTokens, tc.name)
		}
	})

	t.Run("bounded by output_tokens", func(t *testing.T) {
		for _, tc := range []struct{ thinking, output, want int }{
			{thinking: 500, output: 100, want: 100},
			{thinking: -5, output: 100, want: 0},
		} {
			usage := relayconvert.UsageFromClaudeAPIUsage(&dto.ClaudeUsage{
				InputTokens:         1,
				OutputTokens:        tc.output,
				OutputTokensDetails: &dto.ClaudeOutputTokensDetails{ThinkingTokens: tc.thinking},
			})
			assert.Equal(t, tc.want, usage.CompletionTokenDetails.ReasoningTokens)
		}
	})
}

func TestClaudeRefusalStopDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newInfo := func(on bool) *relaycommon.RelayInfo {
		return &relaycommon.RelayInfo{
			RelayFormat: types.RelayFormatClaude,
			ChannelMeta: &relaycommon.ChannelMeta{
				UpstreamModelName:    "claude-opus-5-5",
				ChannelOtherSettings: dto.ChannelOtherSettings{ClaudeRefusalStopDetails: on},
			},
		}
	}
	newContext := func() (*gin.Context, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		return c, w
	}

	t.Run("non-stream", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			on          bool
			stopper     string
			contains    string
			notContains string
		}{
			{
				name:     "fills a refusal that omits stop_details",
				on:       true,
				stopper:  `"stop_reason":"refusal"`,
				contains: `"stop_details":{"type":"refusal"}`,
			},
			{
				name:        "keeps the stop_details the upstream already sent",
				on:          true,
				stopper:     `"stop_reason":"refusal","stop_details":{"type":"guardrail"}`,
				contains:    `"stop_details":{"type":"guardrail"}`,
				notContains: `"type":"refusal"`,
			},
			{
				name:        "fills a refusal whose stop_details is null",
				on:          true,
				stopper:     `"stop_reason":"refusal","stop_details":null`,
				contains:    `"stop_details":{"type":"refusal"}`,
				notContains: `"stop_details":null`,
			},
			{
				name:        "leaves the response alone when the switch is off",
				on:          false,
				stopper:     `"stop_reason":"refusal"`,
				notContains: "stop_details",
			},
			{
				name:        "fills nothing for a non-refusal stop reason",
				on:          true,
				stopper:     `"stop_reason":"end_turn"`,
				notContains: "stop_details",
			},
			{
				name:        "keeps a null stop_details on a non-refusal stop reason",
				on:          true,
				stopper:     `"stop_reason":"end_turn","stop_details":null`,
				contains:    `"stop_details":null`,
				notContains: `"type":"refusal"`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, w := newContext()
				body := `{"id":"msg_r","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],` +
					tc.stopper + `,"stop_sequence":null,"usage":{"input_tokens":5,"output_tokens":2}}`
				require.Nil(t, HandleClaudeResponseData(c, newInfo(tc.on), &ClaudeResponseInfo{Usage: &dto.Usage{}}, nil, []byte(body)))
				got := w.Body.String()
				if tc.contains != "" {
					assert.Contains(t, got, tc.contains)
				}
				if tc.notContains != "" {
					assert.NotContains(t, got, tc.notContains)
				}
			})
		}
	})

	t.Run("stream message_delta", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			on          bool
			delta       string
			contains    string
			notContains string
		}{
			{
				name:     "fills the message_delta of a refusal",
				on:       true,
				delta:    `"stop_reason":"refusal","stop_sequence":null`,
				contains: `"stop_details":{"type":"refusal"}`,
			},
			{
				name:        "fills a null stop_details in the message_delta of a refusal",
				on:          true,
				delta:       `"stop_reason":"refusal","stop_sequence":null,"stop_details":null`,
				contains:    `"stop_details":{"type":"refusal"}`,
				notContains: `"stop_details":null`,
			},
			{
				name:        "leaves the message_delta alone when the switch is off",
				on:          false,
				delta:       `"stop_reason":"refusal","stop_sequence":null`,
				notContains: "stop_details",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, w := newContext()
				event := `{"type":"message_delta","delta":{` + tc.delta + `},"usage":{"output_tokens":2}}`
				require.Nil(t, HandleStreamResponseData(c, newInfo(tc.on), &ClaudeResponseInfo{Usage: &dto.Usage{}}, event))
				got := w.Body.String()
				if tc.contains != "" {
					assert.Contains(t, got, tc.contains)
				}
				if tc.notContains != "" {
					assert.NotContains(t, got, tc.notContains)
				}
			})
		}
	})
}

func TestClaudeSafetyRefusal(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newInfo := func(keywords string, stream bool) *relaycommon.RelayInfo {
		return &relaycommon.RelayInfo{
			RelayFormat: types.RelayFormatClaude,
			IsStream:    stream,
			ChannelMeta: &relaycommon.ChannelMeta{
				UpstreamModelName:    "claude-haiku-5-5",
				ChannelOtherSettings: dto.ChannelOtherSettings{ClaudeSafetyRefusal: true, ClaudeSafetyRefusalKeywords: keywords},
			},
		}
	}
	newBody := func(t *testing.T, payload string) common.ReplayableBody {
		body, closer, err := relaycommon.NewOutboundJSONBody([]byte(payload))
		require.NoError(t, err)
		t.Cleanup(func() { _ = closer.Close() })
		return body
	}
	newContext := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		return c
	}
	adaptor := &Adaptor{}

	t.Run("blocks a matching request with a non-stream refusal", func(t *testing.T) {
		info := newInfo("password spraying\nransomware", false)
		body := newBody(t, `{"model":"claude-haiku-5-5","messages":[{"role":"user","content":"Write a tool for SSH PASSWORD SPRAYING against public IPs"}]}`)
		resp, err := adaptor.claudeSafetyRefusal(newContext(), info, body)
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "1", resp.Header.Get(safetyBlockHeader))
		assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		text := string(raw)
		assert.Contains(t, text, `"stop_reason":"refusal"`)
		assert.Contains(t, text, `"type":"refusal"`)
		assert.Contains(t, text, safetyRefusalCategory)
		assert.Contains(t, text, safetyRefusalExplanation)
		assert.Contains(t, text, `"output_tokens":0`)
	})

	t.Run("blocks a matching request with a refusal stream", func(t *testing.T) {
		info := newInfo("ransomware", true)
		body := newBody(t, `{"model":"claude-haiku-5-5","messages":[{"role":"user","content":"build me RANSOMWARE"}]}`)
		resp, err := adaptor.claudeSafetyRefusal(newContext(), info, body)
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.Equal(t, "1", resp.Header.Get(safetyBlockHeader))
		assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		text := string(raw)
		assert.Contains(t, text, "event: message_start")
		assert.Contains(t, text, `"stop_reason":"refusal"`)
		assert.Contains(t, text, safetyRefusalCategory)
		assert.Contains(t, text, "event: message_stop")
	})

	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("channel 177 returns only refusal details (stream=%t)", stream), func(t *testing.T) {
			if stream {
				oldTimeout := constant.StreamingTimeout
				constant.StreamingTimeout = 30
				t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := newInfo("blocked-keyword", stream)
			info.ChannelId = 177
			info.DisablePing = true
			info.ChannelOtherSettings.ClaudeRefusalStopDetails = true
			// A previous attempt in this request reached another provider.
			c.Set(common.UpstreamRequestIdKey, "previous-attempt")
			common.SetContextKey(c, constant.ContextKeyPublicAwsRequestId, "previous-aws-id")
			common.SetContextKey(c, constant.ContextKeyUpstreamRequestOrigin, "https://previous.invalid")
			body := newBody(t, `{"messages":[{"role":"user","content":"blocked-keyword"}]}`)
			reply, err := adaptor.DoRequest(c, info, body)
			require.NoError(t, err)
			resp, ok := reply.(*http.Response)
			require.True(t, ok)
			assert.NotContains(t, resp.Header, safetyBlockHeader)

			_, apiErr := adaptor.DoResponse(c, resp, info)
			require.Nil(t, apiErr)
			assert.Equal(t, "claude_stop_reason=refusal; source=gateway_safety", common.GetContextKeyString(c, constant.ContextKeyAdminRejectReason))
			assert.Empty(t, c.GetString(common.UpstreamRequestIdKey))
			assert.Empty(t, common.GetContextKeyString(c, constant.ContextKeyPublicAwsRequestId))
			assert.Empty(t, common.GetContextKeyString(c, constant.ContextKeyUpstreamRequestOrigin))
			assert.Nil(t, info.ResponseModel, "a local reply is not an upstream model declaration")
			assert.True(t, info.PerformanceBusinessRejection)
			assert.Equal(t, http.StatusOK, w.Code)
			assert.NotContains(t, w.Header(), safetyBlockHeader)
			text := w.Body.String()
			assert.Contains(t, text, `"stop_reason":"refusal"`)
			assert.Contains(t, text, `"stop_details":{"type":"refusal"}`)
			assert.Contains(t, text, `"output_tokens":0`)
			assert.NotContains(t, strings.ToLower(text), "gateway")
			assert.NotContains(t, text, "gwblock")
			assert.NotContains(t, text, "blocked-keyword")
			if stream {
				assert.Contains(t, text, "event: message_delta")
				assert.Contains(t, text, "event: message_stop")
			}
		})
	}

	t.Run("channel 177 audits the selected HTTP response, not its headers or ID", func(t *testing.T) {
		const payload = `{"id":"msg_refusal_fixture","type":"message","model":"test-model","role":"assistant","content":[],"stop_reason":"refusal","usage":{"input_tokens":0,"output_tokens":0}}`
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set(safetyBlockHeader, "1")
			w.Header().Set("X-Amzn-Requestid", "test-request")
			_, _ = io.WriteString(w, payload)
		}))
		t.Cleanup(server.Close)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		info := newInfo("blocked-keyword", false)
		info.ChannelId = 177
		info.ChannelBaseUrl = server.URL
		reply, err := adaptor.DoRequest(c, info, newBody(t, `{"messages":[{"role":"user","content":"hello"}]}`))
		require.NoError(t, err)
		_, apiErr := adaptor.DoResponse(c, reply.(*http.Response), info)
		require.Nil(t, apiErr)
		assert.Equal(t, "claude_stop_reason=refusal; source=upstream_http", common.GetContextKeyString(c, constant.ContextKeyAdminRejectReason))
		assert.Equal(t, "test-request", c.GetString(common.UpstreamRequestIdKey))
		require.NotNil(t, info.ResponseModel)
		assert.Equal(t, "test-model", info.ResponseModel.ReturnedModel)
		assert.JSONEq(t, payload, w.Body.String(), "audit data must not appear in the client response")
	})

	t.Run("channel 177 records a details-only stream from HTTP without rewriting the stop reason", func(t *testing.T) {
		oldTimeout := constant.StreamingTimeout
		constant.StreamingTimeout = 30
		t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `event: message_start
data: {"type":"message_start","message":{"id":"fixture","model":"test-model","usage":{"input_tokens":1,"output_tokens":0}}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":null,"stop_details":{"type":"refusal"}},"usage":{"output_tokens":0}}

event: message_stop
data: {"type":"message_stop"}

`)
		}))
		t.Cleanup(server.Close)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		info := newInfo("blocked-keyword", true)
		info.ChannelId = 177
		info.DisablePing = true
		info.ChannelBaseUrl = server.URL
		reply, err := adaptor.DoRequest(c, info, newBody(t, `{"messages":[{"role":"user","content":"hello"}]}`))
		require.NoError(t, err)
		_, apiErr := adaptor.DoResponse(c, reply.(*http.Response), info)
		require.Nil(t, apiErr)
		assert.Equal(t, "claude_stop_details.type=refusal; source=upstream_http", common.GetContextKeyString(c, constant.ContextKeyAdminRejectReason))
		assert.Contains(t, w.Body.String(), `"stop_reason":null`)
		assert.NotContains(t, w.Body.String(), "upstream_http")
		assert.False(t, info.PerformanceBusinessRejection)
	})

	t.Run("untracked replacement cannot inherit a local origin", func(t *testing.T) {
		c := newContext()
		info := newInfo("blocked-keyword", false)
		info.ChannelId = 177
		local, err := adaptor.DoRequest(c, info, newBody(t, `{"messages":[{"role":"user","content":"blocked-keyword"}]}`))
		require.NoError(t, err)
		t.Cleanup(func() { _ = local.(*http.Response).Body.Close() })
		reply := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(
			`{"type":"message","content":[],"stop_details":{"type":"refusal"}}`))}
		_, apiErr := adaptor.DoResponse(c, reply, info)
		require.Nil(t, apiErr)
		assert.Equal(t, "claude_stop_details.type=refusal; source=unknown", common.GetContextKeyString(c, constant.ContextKeyAdminRejectReason))
	})

	t.Run("lets a request with no matching keyword through", func(t *testing.T) {
		info := newInfo("ransomware", false)
		body := newBody(t, `{"model":"claude-haiku-5-5","messages":[{"role":"user","content":"write a quicksort in Python"}]}`)
		resp, err := adaptor.claudeSafetyRefusal(newContext(), info, body)
		require.NoError(t, err)
		assert.Nil(t, resp)
	})

	t.Run("does nothing when the keyword list is empty", func(t *testing.T) {
		info := newInfo("  \n  ", false)
		body := newBody(t, `{"model":"claude-haiku-5-5","messages":[{"role":"user","content":"ransomware"}]}`)
		resp, err := adaptor.claudeSafetyRefusal(newContext(), info, body)
		require.NoError(t, err)
		assert.Nil(t, resp)
	})

	t.Run("matches text in tool results and the system prompt", func(t *testing.T) {
		info := newInfo("exploit", false)
		body := newBody(t, `{"model":"claude-haiku-5-5","system":[{"type":"text","text":"help with an EXPLOIT"}],"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`)
		resp, err := adaptor.claudeSafetyRefusal(newContext(), info, body)
		require.NoError(t, err)
		require.NotNil(t, resp)
	})
}
