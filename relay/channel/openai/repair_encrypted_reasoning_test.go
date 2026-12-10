package openai

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A Codex account pool rejects encrypted reasoning from another account with
// 200, its own codex.* events and an error event that nests the upstream's 400.
func poolRejectionStream(code string) string {
	return "event: codex.rate_limits\ndata: {\"type\":\"codex.rate_limits\"}\n\n" +
		"event: codex.response.metadata\ndata: {\"type\":\"codex.response.metadata\"}\n\n" +
		"event: error\ndata: " + fmt.Sprintf(`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":%q,"message":"The encrypted content could not be verified.","param":null}}`, code) + "\n\n"
}

// The account pool behind a channel opens its streams with response.created,
// which repeats the request's instructions, and response.in_progress.
var poolOpening = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\",\"status\":\"in_progress\",\"instructions\":\"" + strings.Repeat("x", 20000) + "\"}}\n\n" +
	"event: response.in_progress\ndata: {\"type\":\"response.in_progress\",\"response\":{\"id\":\"r\",\"status\":\"in_progress\"}}\n\n"

func TestDoResponsesRequestDropsUnverifiableReasoning(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	const (
		reasoning  = `{"type":"reasoning","summary":[],"encrypted_content":"gAAAA1"}`
		compaction = `{"type":"compaction","encrypted_content":"gAAAA2"}`
		user       = `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}`
		call       = `{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}"}`
		output     = `{"type":"function_call_output","call_id":"c1","output":"ok"}`
		accepted   = "event: codex.rate_limits\ndata: {\"type\":\"codex.rate_limits\"}\n\nevent: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\"}}\n\n"
		rejected   = `{"error":{"message":"The encrypted content could not be verified.","type":"invalid_request_error","param":"","code":"invalid_encrypted_content"}}`
		serverFail = "event: error\ndata: {\"type\":\"error\",\"status\":500,\"error\":{\"type\":\"server_error\",\"message\":\"busy\"}}\n\n"
	)
	var (
		openedRejection = poolOpening + "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"code\":\"invalid_encrypted_content\",\"message\":\"The encrypted content could not be verified.\",\"param\":null}}\n\n"
		failedRejection = poolOpening + "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"r\",\"status\":\"failed\",\"error\":{\"code\":\"invalid_encrypted_content\",\"message\":\"The encrypted content could not be verified.\"}}}\n\n"
		namedRejection  = "event: error\ndata: {\"error\":{\"code\":\"invalid_encrypted_content\",\"message\":\"The encrypted content could not be verified.\"}}\n\n"
		failedOther     = poolOpening + "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"r\",\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"busy\"}}}\n\n"
		openedAccepted  = poolOpening + "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\"}}\n\n"
	)
	input := func(items ...string) string {
		body := `{"model":"gpt-6-astra","store":false,"input":[`
		for i, item := range items {
			if i > 0 {
				body += ","
			}
			body += item
		}
		return body + `]}`
	}
	tests := []struct {
		name string
		off  bool
		// replies are the upstream's answers in turn: a code is a streamed
		// rejection with that code, "400" the JSON rejection, anything else a
		// stream sent as it is.
		replies []string
		body    string
		// sent are the bodies the upstream receives after the first.
		sent       []string
		wantStatus int
		wantReply  string
	}{
		{
			name:       "a streamed rejection is sent again without the reasoning",
			replies:    []string{invalidEncryptedContent, accepted},
			body:       input(user, reasoning, call, output, reasoning, user),
			sent:       []string{input(user, call, output, user)},
			wantStatus: http.StatusOK,
			wantReply:  accepted,
		},
		{
			name:       "a rejection answered with 400 is repaired the same way",
			replies:    []string{"400", accepted},
			body:       input(reasoning, user),
			sent:       []string{input(user)},
			wantStatus: http.StatusOK,
			wantReply:  accepted,
		},
		{
			name:       "the compacted history goes after the reasoning",
			replies:    []string{invalidEncryptedContent, invalidEncryptedContent, accepted},
			body:       input(compaction, reasoning, user),
			sent:       []string{input(compaction, user), input(user)},
			wantStatus: http.StatusOK,
			wantReply:  accepted,
		},
		{
			name:       "a rejection after the pool's opening events is sent again without the reasoning",
			replies:    []string{openedRejection, accepted},
			body:       input(user, reasoning, user),
			sent:       []string{input(user, user)},
			wantStatus: http.StatusOK,
			wantReply:  accepted,
		},
		{
			name:       "a response.failed rejection is repaired the same way",
			replies:    []string{failedRejection, accepted},
			body:       input(reasoning, user),
			sent:       []string{input(user)},
			wantStatus: http.StatusOK,
			wantReply:  accepted,
		},
		{
			name:       "an error named only by its SSE event is repaired the same way",
			replies:    []string{namedRejection, accepted},
			body:       input(reasoning, user),
			sent:       []string{input(user)},
			wantStatus: http.StatusOK,
			wantReply:  accepted,
		},
		{
			name:       "a response.failed rejection with nothing left to drop is answered as 400",
			replies:    []string{failedRejection},
			body:       input(user),
			wantStatus: http.StatusBadRequest,
			wantReply:  rejected,
		},
		{
			name:       "a failed response that rejects nothing reaches the client as it is",
			replies:    []string{failedOther},
			body:       input(reasoning, user),
			wantStatus: http.StatusOK,
			wantReply:  failedOther,
		},
		{
			name:       "an answer after long opening events reaches the client as it is",
			replies:    []string{openedAccepted},
			body:       input(reasoning, user),
			wantStatus: http.StatusOK,
			wantReply:  openedAccepted,
		},
		{
			name:       "a request with nothing left to drop keeps its rejection",
			replies:    []string{invalidEncryptedContent},
			body:       input(user),
			wantStatus: http.StatusBadRequest,
			wantReply:  rejected,
		},
		{
			name:       "a rejection after both repairs stands",
			replies:    []string{invalidEncryptedContent, invalidEncryptedContent, invalidEncryptedContent},
			body:       input(compaction, reasoning, user),
			sent:       []string{input(compaction, user), input(user)},
			wantStatus: http.StatusBadRequest,
			wantReply:  rejected,
		},
		{
			name:       "another streamed rejection is answered as 400 without a resend",
			replies:    []string{"invalid_value"},
			body:       input(reasoning, user),
			wantStatus: http.StatusBadRequest,
			wantReply:  `{"error":{"message":"The encrypted content could not be verified.","type":"invalid_request_error","param":"","code":"invalid_value"}}`,
		},
		{
			name:       "a stream error that rejects nothing reaches the client as it is",
			replies:    []string{serverFail},
			body:       input(reasoning, user),
			wantStatus: http.StatusOK,
			wantReply:  serverFail,
		},
		{
			name:       "a channel without the setting keeps the rejecting stream",
			off:        true,
			replies:    []string{invalidEncryptedContent},
			body:       input(reasoning, user),
			wantStatus: http.StatusOK,
			wantReply:  poolRejectionStream(invalidEncryptedContent),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var sent []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				sent = append(sent, string(body))
				reply := tt.replies[len(sent)-1]
				switch reply {
				case "400":
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":{"message":"The encrypted content could not be verified.","type":"invalid_request_error","param":null,"code":"invalid_encrypted_content"}}`)
				case invalidEncryptedContent, "invalid_value":
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, poolRejectionStream(reply))
				default:
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, reply)
				}
			}))
			t.Cleanup(server.Close)

			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			info := &relaycommon.RelayInfo{
				RelayMode:      relayconstant.RelayModeResponses,
				RequestURLPath: "/v1/responses",
				ChannelMeta:    &relaycommon.ChannelMeta{ChannelBaseUrl: server.URL, UpstreamModelName: "gpt-6-astra"},
			}
			info.ChannelOtherSettings.ReasoningRepair = !tt.off
			body, closer, err := relaycommon.NewOutboundJSONBody([]byte(tt.body))
			require.NoError(t, err)
			t.Cleanup(func() { _ = closer.Close() })

			out, err := (&Adaptor{}).DoRequest(c, info, body)
			require.NoError(t, err)
			resp := out.(*http.Response)
			defer resp.Body.Close()
			reply, err := io.ReadAll(resp.Body)
			require.NoError(t, err)

			assert.Equal(t, append([]string{tt.body}, tt.sent...), sent)
			assert.Equal(t, tt.wantStatus, resp.StatusCode)
			if tt.wantStatus == http.StatusBadRequest {
				assert.JSONEq(t, tt.wantReply, string(reply))
				return
			}
			assert.Equal(t, tt.wantReply, string(reply))
		})
	}
}

func TestDescribeEncryptedInputShowsShapesWithoutContent(t *testing.T) {
	body := `{"model":"gpt-6-astra","input":[` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"secret question"}]},` +
		`{"type":"message","role":"assistant","id":"amsg_01a2","content":[{"type":"encrypted_text","encrypted_content":"gAAAAsecret1"}]},` +
		`{"type":"function_call","call_id":"c1","name":"shell","arguments":"{\"cmd\":\"cat secret\"}"},` +
		`{"type":"function_call_output","call_id":"c1","output":"secret output"},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"a much longer secret question"}]},` +
		`{"type":"function_call_output","call_id":"c2","output":[{"type":"input_text","encrypted_output":"gAAAAsecret2"}]},` +
		`{"type":"message","role":"assistant","id":"amsg_01a3","content":[{"type":"encrypted_text","encrypted_content":"gAAAAsecret3"}],"secret key":1},` +
		`{"type":"secret type with spaces"}` +
		`]}`
	got := describeEncryptedInput([]byte(body), "The encrypted content for item amsg_01a3 could not be verified.")

	assert.NotContains(t, got, "secret question")
	assert.NotContains(t, got, "gAAAA")
	assert.NotContains(t, got, "cat secret")
	assert.NotContains(t, got, "secret key")
	assert.NotContains(t, got, "secret type")
	assert.Contains(t, got, `rejection "The encrypted content for item amsg_01a3 could not be verified."`)
	assert.Contains(t, got, "items message/user=2, message/assistant=2, function_call=1, function_call_output=2, str23=1;")
	assert.Contains(t, got, "shapes named {type:message,role:assistant,id:str9,content:[1x{type:encrypted_text,encrypted_content:str12}],?:num} | ")
	assert.Contains(t, got, "{type:function_call_output,call_id:str2,output:str13}")
	assert.Contains(t, got, "{type:function_call_output,call_id:str2,output:[1x{type:input_text,encrypted_output:str12}]}")
	assert.Equal(t, 1, strings.Count(got, "{type:message,role:user,"), got)
}
