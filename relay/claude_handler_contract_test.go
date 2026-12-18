package relay

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestClaudeBetaHeaderContains(t *testing.T) {
	const beta = "context-management-2025-06-27"
	if !claudeBetaHeaderContains("interleaved-thinking-2025-05-14, "+beta, beta) {
		t.Fatal("expected beta token in comma-separated header")
	}
	for _, header := range []string{"", "context-management-2025-06-2", "CONTEXT-MANAGEMENT-2025-06-27", "other-beta"} {
		if claudeBetaHeaderContains(header, beta) {
			t.Fatalf("unexpected match for %q", header)
		}
	}
}

func TestNativeNormalizedClaudeRejection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{}`))
	for _, display := range []string{"summarized", "omitted"} {
		request := &dto.ClaudeRequest{OutputConfig: []byte(`{"thinking_display":"` + display + `"}`)}
		if got := nativeNormalizedClaudeRejection(c, request); got != "" {
			t.Fatalf("valid display rejected: %s", got)
		}
	}
	request := &dto.ClaudeRequest{OutputConfig: []byte(`{"thinking_display":"bogus"}`)}
	if got := nativeNormalizedClaudeRejection(c, request); got == "" {
		t.Fatal("invalid thinking_display enum must be rejected")
	}
	request = &dto.ClaudeRequest{Model: "claude-fable-5-2"}
	invalidTemp := 0.5
	request.Temperature = &invalidTemp
	if got := nativeNormalizedClaudeRejection(c, request); got == "" {
		t.Fatal("non-default temperature for a fifth-generation model must be rejected")
	}
	c.Request.Header.Set("anthropic-beta", "context-1m-2025-08-07, unknown-beta")
	if got := nativeNormalizedClaudeRejection(c, &dto.ClaudeRequest{}); got == "" {
		t.Fatal("unknown beta token must be rejected")
	}
}

func TestStrictClaudeCompactionBeta(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	const only = `{"edits":[{"type":"compact_20260112","trigger":{"type":"input_tokens","value":50000}}]}`
	const mixed = `{"edits":[{"type":"compact_20260112"},{"type":"clear_tool_uses_20250919"}]}`
	c.Request.Header.Set("anthropic-beta", "compact-2026-01-12")
	assert.NotEmpty(t, claudeContextBetaRejection(c, []byte(only)))
	common.SetContextKey(c, constant.ContextKeyStrictClaude, true)
	assert.Empty(t, claudeContextBetaRejection(c, []byte(only)))
	assert.NotEmpty(t, claudeContextBetaRejection(c, []byte(mixed)))
	c.Request.Header.Set("anthropic-beta", "other")
	c.Request.Header.Add("anthropic-beta", "compact-2026-01-12")
	assert.Empty(t, claudeContextBetaRejection(c, []byte(only)))
	assert.NotEmpty(t, claudeContextBetaRejection(c, []byte(`{"edits":[]}`)))
	c.Request.Header.Del("anthropic-beta")
	assert.Equal(t, "context_management requires the anthropic-beta header compact-2026-01-12", claudeContextBetaRejection(c, []byte(only)))
	c.Request.Header.Set("anthropic-beta", "context-management-2025-06-27")
	assert.Empty(t, claudeContextBetaRejection(c, []byte(mixed)))
}
