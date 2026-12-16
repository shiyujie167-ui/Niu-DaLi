package relay

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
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
