package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResetStatusCode(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name             string
		statusCode       int
		statusCodeConfig string
		expectedCode     int
	}{
		{
			name:             "map string value",
			statusCode:       429,
			statusCodeConfig: `{"429":"503"}`,
			expectedCode:     503,
		},
		{
			name:             "map int value",
			statusCode:       429,
			statusCodeConfig: `{"429":503}`,
			expectedCode:     503,
		},
		{
			name:             "skip invalid string value",
			statusCode:       429,
			statusCodeConfig: `{"429":"bad-code"}`,
			expectedCode:     429,
		},
		{
			name:             "skip status code 200",
			statusCode:       200,
			statusCodeConfig: `{"200":503}`,
			expectedCode:     200,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			newAPIError := &types.NewAPIError{
				StatusCode: tc.statusCode,
			}
			ResetStatusCode(newAPIError, tc.statusCodeConfig)
			require.Equal(t, tc.expectedCode, newAPIError.StatusCode)
		})
	}
}

func TestRelayErrorHandlerTruncatesInvalidJSONBodyInLog(t *testing.T) {
	withDebugEnabled(t, false)

	body := strings.Repeat("b", common.LocalLogContentLimit+256)
	var logBuffer bytes.Buffer

	common.LogWriterMu.Lock()
	oldWriter := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &logBuffer
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = oldWriter
		common.LogWriterMu.Unlock()
	})

	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, "bad response status code 500", newAPIError.Error())
	require.Contains(t, logBuffer.String(), "[truncated")
	require.Contains(t, logBuffer.String(), fmt.Sprintf("original_length=%d", len(body)))
	require.NotContains(t, logBuffer.String(), strings.Repeat("b", common.LocalLogContentLimit+1))
}

func TestRelayErrorHandlerKeepsStructuredErrorMessage(t *testing.T) {
	message := strings.Repeat("c", common.LocalLogContentLimit+256)
	body := `{"message":"` + message + `"}`
	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, message, newAPIError.Error())
}

func TestRelayErrorHandlerKeepsOpenAIErrorMessage(t *testing.T) {
	message := strings.Repeat("d", common.LocalLogContentLimit+256)
	body := `{"error":{"message":"` + message + `","type":"server_error","code":"server_error"}}`
	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, message, newAPIError.Error())
}

// A Claude client gets the type the upstream gave or, when it gave none, the
// official one for the status. What OpenAI clients get stays as it was.
func TestRelayErrorHandlerClaudeErrorType(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		claudeType string
		openAIType string
		openAICode any
	}{
		{"Claude error", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"rejected"}}`, "invalid_request_error", "invalid_request_error", nil},
		{"Claude error with another type than its status", 400, `{"type":"error","error":{"type":"overloaded_error","message":"rejected"}}`, "overloaded_error", "overloaded_error", nil},
		{"the type the gateway fills in, given by the upstream", 502, `{"type":"error","error":{"type":"upstream_error","message":"rejected"}}`, "upstream_error", "upstream_error", nil},
		{"OpenAI error", 401, `{"error":{"message":"rejected","type":"invalid_request_error","code":"invalid_api_key"}}`, "invalid_request_error", "invalid_request_error", "invalid_api_key"},
		{"Gemini error", 400, `{"error":{"code":400,"message":"rejected","status":"INVALID_ARGUMENT"}}`, "invalid_request_error", "upstream_error", float64(400)},
		{"message alone", 429, `{"message":"rejected"}`, "rate_limit_error", "bad_response_status_code", types.ErrorCodeBadResponseStatusCode},
		{"no JSON", 502, `<html>rejected</html>`, "api_error", "bad_response_status_code", types.ErrorCodeBadResponseStatusCode},
		{"no type, 400", 400, `{"error":{"message":"rejected"}}`, "invalid_request_error", "upstream_error", nil},
		{"no type, 401", 401, `{"error":{"message":"rejected"}}`, "authentication_error", "upstream_error", nil},
		{"no type, 402", 402, `{"error":{"message":"rejected"}}`, "billing_error", "upstream_error", nil},
		{"no type, 403", 403, `{"error":{"message":"rejected"}}`, "permission_error", "upstream_error", nil},
		{"no type, 404", 404, `{"error":{"message":"rejected"}}`, "not_found_error", "upstream_error", nil},
		{"no type, 409", 409, `{"error":{"message":"rejected"}}`, "conflict_error", "upstream_error", nil},
		{"no type, 413", 413, `{"error":{"message":"rejected"}}`, "request_too_large", "upstream_error", nil},
		{"no type, 422", 422, `{"error":{"message":"rejected"}}`, "invalid_request_error", "upstream_error", nil},
		{"no type, 429", 429, `{"error":{"message":"rejected"}}`, "rate_limit_error", "upstream_error", nil},
		{"no type, 500", 500, `{"error":{"message":"rejected"}}`, "api_error", "upstream_error", nil},
		{"no type, 503", 503, `{"error":{"message":"rejected"}}`, "overloaded_error", "upstream_error", nil},
		{"no type, 504", 504, `{"error":{"message":"rejected"}}`, "timeout_error", "upstream_error", nil},
		{"no type, 529", 529, `{"error":{"message":"rejected"}}`, "overloaded_error", "upstream_error", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}

			apiErr := RelayErrorHandler(context.Background(), resp, false)

			require.NotNil(t, apiErr)
			assert.Equal(t, tc.status, apiErr.StatusCode)
			assert.Equal(t, types.ClaudeError{Type: tc.claudeType, Message: apiErr.Error()}, apiErr.ToClaudeError())
			openAIError := apiErr.ToOpenAIError()
			assert.Equal(t, tc.openAIType, openAIError.Type)
			assert.Equal(t, tc.openAICode, openAIError.Code)
		})
	}
}

// A busy account pool is worth another channel, whatever status it answers with.
// Any other 400 is the request's fault on every channel.
func TestRelayErrorHandlerRetriesBusyAccountPool(t *testing.T) {
	tests := []struct {
		name, body string
		status     int
		retry      bool
	}{
		{"error object", `{"error":{"message":"No available accounts: no available accounts (request id: 1)","type":"new_api_error"},"type":"error"}`, http.StatusServiceUnavailable, true},
		{"message alone", `{"message":"no available accounts"}`, http.StatusServiceUnavailable, true},
		{"rejection quoting the phrase", `{"error":{"message":"tools.0.name: 'No available accounts' is invalid","type":"invalid_request_error"}}`, http.StatusBadRequest, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(tc.body))}

			apiErr := RelayErrorHandler(context.Background(), resp, false)

			require.NotNil(t, apiErr)
			assert.Equal(t, tc.status, apiErr.StatusCode)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			assert.Equal(t, tc.retry, ShouldRetryRelayError(c, apiErr, 1))
		})
	}
}

func TestRelayErrorHandlerKeepsInvalidJSONBodyInDebugLog(t *testing.T) {
	withDebugEnabled(t, true)

	body := strings.Repeat("e", common.LocalLogContentLimit+256)
	var logBuffer bytes.Buffer

	common.LogWriterMu.Lock()
	oldWriter := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &logBuffer
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = oldWriter
		common.LogWriterMu.Unlock()
	})

	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.NotContains(t, logBuffer.String(), "[truncated")
	require.Contains(t, logBuffer.String(), body)
}

func withDebugEnabled(t *testing.T, enabled bool) {
	t.Helper()

	oldDebug := common.DebugEnabled
	common.DebugEnabled = enabled
	t.Cleanup(func() {
		common.DebugEnabled = oldDebug
	})
}
