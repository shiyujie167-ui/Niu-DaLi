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

func TestClaudeCompactionBeta(t *testing.T) {
	const only = `{"edits":[{"type":"compact_20260112","trigger":{"type":"input_tokens","value":50000}}]}`
	const mixed = `{"edits":[{"type":"compact_20260112"},{"type":"clear_tool_uses_20250919"}]}`
	const clearing = `{"edits":[{"type":"clear_tool_uses_20250919"}]}`
	const compact = "compact-2026-01-12"
	const general = "context-management-2025-06-27"
	for _, tc := range []struct {
		name, management string
		betas            []string
		missing          string
	}{
		{"compaction with its own beta", only, []string{compact}, ""},
		{"compaction with its own beta on a second line", only, []string{"other", compact}, ""},
		{"compaction with the general beta", only, []string{general}, ""},
		{"compaction with both betas", only, []string{compact + "," + general}, ""},
		{"compaction without a beta", only, nil, compact},
		{"compaction with an unrelated beta", only, []string{"other"}, compact},
		{"mixed edits with the compaction beta", mixed, []string{compact}, general},
		{"mixed edits with the general beta", mixed, []string{general}, ""},
		{"clearing with the compaction beta", clearing, []string{compact}, general},
		{"clearing without a beta", clearing, nil, general},
		{"clearing with the general beta", clearing, []string{general}, ""},
		{"no edits with the compaction beta", `{"edits":[]}`, []string{compact}, general},
	} {
		want := ""
		if tc.missing != "" {
			want = "context_management requires the anthropic-beta header " + tc.missing
		}
		for _, strict := range []bool{false, true} {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			for _, beta := range tc.betas {
				c.Request.Header.Add("anthropic-beta", beta)
			}
			common.SetContextKey(c, constant.ContextKeyStrictClaude, strict)
			assert.Equal(t, want, claudeContextBetaRejection(c, []byte(tc.management)), "%s, strict=%t", tc.name, strict)
		}
	}
}
