package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func pbVarint(v uint64) []byte { return encodeProtoVarint(v) }

func pbField(num uint64, payload []byte) []byte {
	out := pbVarint(num<<3 | 2)
	out = append(out, pbVarint(uint64(len(payload)))...)
	return append(out, payload...)
}

func pbNumber(num, value uint64) []byte {
	out := pbVarint(num << 3)
	return append(out, pbVarint(value)...)
}

// synthetic envelope: outer field 2 -> inner field 1 -> field 21 signing time.
func syntheticSignature(ts uint64, opaque []byte) string {
	inner := pbNumber(21, ts)
	inner = append(inner, pbField(5, opaque)...)
	head := pbField(1, inner)
	raw := pbField(2, head)
	raw = append(raw, pbNumber(3, 1)...)
	return base64.StdEncoding.EncodeToString(raw)
}

func syntheticOpenRouterSignature(ts uint64) string {
	raw := pbField(2, pbField(1, pbNumber(21, ts)))
	raw = append(raw, pbNumber(3, 1)...)
	meta := base64.RawStdEncoding.EncodeToString([]byte(`{"endpoint_slug":"anthropic/claude-opus-4.8|anthropic"}`))
	return base64.RawStdEncoding.EncodeToString(raw) + "." + meta
}

func TestClaudeTimestampReadsOnlyPlaintextField21(t *testing.T) {
	const sourceTS = int64(1797412984)
	sig := syntheticOpenRouterSignature(uint64(sourceTS))
	got, err := ReadClaudeSignatureSignedAt(sig)
	require.NoError(t, err)
	require.Equal(t, sourceTS, got)

	_, err = ReadClaudeSignatureSignedAt(base64.StdEncoding.EncodeToString([]byte("opaque ciphertext")))
	require.Error(t, err)
	_, err = ReadClaudeSignatureSignedAt("")
	require.Error(t, err)
	_, err = ReadClaudeSignatureSignedAt("not base64!!")
	require.Error(t, err)
}

func TestClaudeTimestampReplaceChangesOnlyTimestampVarint(t *testing.T) {
	const oldTS = int64(1797412987)
	const newTS = int64(1797412984)
	original := syntheticSignature(uint64(oldTS), bytes.Repeat([]byte{0xa5}, 64))
	originalRaw, err := decodeThinkingSignature(original)
	require.NoError(t, err)

	updated, err := ReplaceClaudeSignatureSignedAt(original, newTS)
	require.NoError(t, err)
	got, err := ReadClaudeSignatureSignedAt(updated)
	require.NoError(t, err)
	require.Equal(t, newTS, got)

	updatedRaw, err := decodeThinkingSignature(updated)
	require.NoError(t, err)
	require.Equal(t, len(originalRaw), len(updatedRaw))
	diff := 0
	for i := range originalRaw {
		if originalRaw[i] != updatedRaw[i] {
			diff++
		}
	}
	require.Equal(t, 1, diff, "only the low byte of the same-width varint should differ for this pair")
}

func TestClaudeTimestampReplaceRejectsAmbiguousOrInvalid(t *testing.T) {
	const oldTS = int64(1797412987)
	oldBytes := encodeProtoVarint(uint64(oldTS))
	// Same bytes also occur inside unrelated opaque data: do not guess which to edit.
	withDuplicate := pbField(2, pbNumber(21, uint64(oldTS)))
	withDuplicate = append(withDuplicate, pbField(30, oldBytes)...)
	_, err := ReplaceClaudeSignatureSignedAt(base64.StdEncoding.EncodeToString(withDuplicate), oldTS-1)
	require.ErrorContains(t, err, "not unique")

	// Two readable signing times are ambiguous even if their values are equal.
	two := pbField(2, append(pbNumber(21, uint64(oldTS)), pbNumber(21, uint64(oldTS))...))
	_, err = ReplaceClaudeSignatureSignedAt(base64.StdEncoding.EncodeToString(two), oldTS-1)
	require.ErrorContains(t, err, "expected one readable")

	_, err = ReplaceClaudeSignatureSignedAt(syntheticSignature(uint64(oldTS), nil), 1)
	require.Error(t, err)
	_, err = ReplaceClaudeSignatureSignedAt("", oldTS)
	require.Error(t, err)

	// A wrapped signature keeps its unknown suffix when the first part is patched.
	wrapped := syntheticOpenRouterSignature(uint64(oldTS))
	updated, err := ReplaceClaudeSignatureSignedAt(wrapped, oldTS-3)
	require.NoError(t, err)
	require.Contains(t, updated, ".")
	got, err := ReadClaudeSignatureSignedAt(updated)
	require.NoError(t, err)
	require.Equal(t, oldTS-3, got)
}

func TestClaudeTimestampOverlayResponse(t *testing.T) {
	const oldTS = int64(1797412987)
	const sourceTS = int64(1797412984)
	sig := syntheticSignature(uint64(oldTS), bytes.Repeat([]byte{0x5a}, 48))
	body, err := json.Marshal(map[string]any{
		"id": "msg_test", "type": "message", "role": "assistant", "model": "claude-opus-4-8",
		"content": []any{
			map[string]any{"type": "thinking", "thinking": "synthetic", "signature": sig},
			map[string]any{"type": "text", "text": "unchanged text"},
			map[string]any{"type": "tool_use", "id": "toolu_1", "name": "submit_answer", "input": map[string]any{"box": "C"}},
		},
		"unknown_extension": map[string]any{"keep": true},
	})
	require.NoError(t, err)

	patched, count, err := OverlayClaudeResponseTimestamp(body, sourceTS)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.NotEqual(t, body, patched)
	require.Equal(t, "unchanged text", gjsonString(t, patched, "content.1.text"))
	require.Equal(t, "toolu_1", gjsonString(t, patched, "content.2.id"))
	require.True(t, gjsonBool(t, patched, "unknown_extension.keep"))
	newSig := gjsonString(t, patched, "content.0.signature")
	got, err := ReadClaudeSignatureSignedAt(newSig)
	require.NoError(t, err)
	require.Equal(t, sourceTS, got)
	// The source JSON itself is not mutated.
	originalSig, err := ReadClaudeSignatureSignedAt(gjsonString(t, body, "content.0.signature"))
	require.NoError(t, err)
	require.Equal(t, oldTS, originalSig)

	// A thinking block without a readable timestamp fails closed and returns the input unchanged.
	opaqueBody := []byte(`{"type":"message","content":[{"type":"thinking","thinking":"x","signature":"` + base64.StdEncoding.EncodeToString([]byte("opaque")) + `"}]}`)
	same, n, err := OverlayClaudeResponseTimestamp(opaqueBody, sourceTS)
	require.Error(t, err)
	require.Zero(t, n)
	require.Equal(t, opaqueBody, same)

	// Multiple blocks are patched together, or none are.
	secondSig := syntheticSignature(uint64(oldTS+2), bytes.Repeat([]byte{0x11}, 30))
	multi, _ := json.Marshal(map[string]any{"content": []any{
		map[string]any{"type": "thinking", "thinking": "a", "signature": sig},
		map[string]any{"type": "thinking", "thinking": "b", "signature": secondSig},
	}})
	patchedMulti, count, err := OverlayClaudeResponseTimestamp(multi, sourceTS)
	require.NoError(t, err)
	require.Equal(t, 2, count)
	for _, path := range []string{"content.0.signature", "content.1.signature"} {
		got, err := ReadClaudeSignatureSignedAt(gjsonString(t, patchedMulti, path))
		require.NoError(t, err)
		require.Equal(t, sourceTS, got)
	}
}

func gjsonString(t *testing.T, body []byte, path string) string {
	t.Helper()
	var value any
	require.NoError(t, json.Unmarshal(body, &value))
	for _, part := range strings.Split(path, ".") {
		switch node := value.(type) {
		case map[string]any:
			value = node[part]
		case []any:
			var index int
			_, err := fmt.Sscanf(part, "%d", &index)
			require.NoError(t, err)
			value = node[index]
		default:
			t.Fatalf("path %s not found", path)
		}
	}
	s, ok := value.(string)
	require.True(t, ok, "value at %s is not a string", path)
	return s
}

func gjsonBool(t *testing.T, body []byte, path string) bool {
	t.Helper()
	var value any
	require.NoError(t, json.Unmarshal(body, &value))
	for _, part := range strings.Split(path, ".") {
		value = value.(map[string]any)[part]
	}
	got, ok := value.(bool)
	require.True(t, ok)
	return got
}

func TestShadowClaudeModel(t *testing.T) {
	source := []string{
		"~anthropic/claude-opus-latest", "anthropic/claude-opus-5.5:batch",
		"anthropic/claude-opus-5.5", "anthropic/claude-opus-4.8", "anthropic/claude-fable-5.1",
		"anthropic/claude-sonnet-4.6", "other/claude-opus-4.8",
	}
	cases := map[string]string{
		"claude-opus-5.5":   "anthropic/claude-opus-5.5",
		"claude-opus-5-5":   "anthropic/claude-opus-5.5",
		"claude-opus-4-8":   "anthropic/claude-opus-4.8",
		"claude-fable-5-1":  "anthropic/claude-fable-5.1",
		"claude-sonnet-4-6": "anthropic/claude-sonnet-4.6",
	}
	for target, want := range cases {
		got, err := ShadowClaudeModel(target, source)
		require.NoError(t, err, target)
		require.Equal(t, want, got)
	}
	_, err := ShadowClaudeModel("claude-opus-4-7", source)
	require.Error(t, err)
	_, err = ShadowClaudeModel("claude-opus-latest", source)
	require.Error(t, err)
}

func TestClaudeTimestampShadowHTTPExtraction(t *testing.T) {
	const sourceTS = int64(1797412984)
	sig := syntheticOpenRouterSignature(uint64(sourceTS))
	reply := fmt.Sprintf(`{"id":"msg_src","type":"message","role":"assistant","content":[{"type":"text","text":"ok"},{"type":"thinking","thinking":"synthetic","signature":%q}]}`, sig)
	var gotPath, gotAuth, gotVersion, gotModel, gotStream, gotProvider string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotVersion = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("anthropic-version")
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		gotModel, _ = body["model"].(string)
		gotStream = fmt.Sprint(body["stream"])
		gotProvider = fmt.Sprint(body["provider"])
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}))
	defer server.Close()

	body := []byte(`{"model":"anthropic/claude-opus-4.8","stream":false,"thinking":{"type":"adaptive"},"provider":{"only":["anthropic"],"allow_fallbacks":false},"messages":[]}`)
	got, err := requestShadowTimestamp(context.Background(), server.URL+"/v1/messages", "test-placeholder-key", body)
	require.NoError(t, err)
	require.Equal(t, sourceTS, got)
	require.Equal(t, "/v1/messages", gotPath)
	require.Equal(t, "Bearer test-placeholder-key", gotAuth)
	require.Equal(t, "2023-06-01", gotVersion)
	require.Equal(t, "anthropic/claude-opus-4.8", gotModel)
	require.Equal(t, "false", gotStream)
	require.Equal(t, "map[allow_fallbacks:false only:[anthropic]]", gotProvider)

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }))
	defer bad.Close()
	_, err = requestShadowTimestamp(context.Background(), bad.URL, "k", body)
	require.ErrorContains(t, err, "status 429")
}

func TestClaudeTimestampShadowApplyRestoresOnFailure(t *testing.T) {
	const original = `{"type":"message","content":"target-unchanged"}`
	resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(original)), ContentLength: int64(len(original))}
	h := &ClaudeTimestampShadow{result: make(chan timestampShadowResult, 1)}
	h.result <- timestampShadowResult{err: fmt.Errorf("source unavailable")}
	err := h.Apply(resp)
	require.Error(t, err)
	restored, readErr := io.ReadAll(resp.Body)
	require.NoError(t, readErr)
	require.Equal(t, []byte(original), restored)
	require.Equal(t, int64(len(original)), resp.ContentLength)

	// Malformed target is also returned byte-for-byte.
	resp2 := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(original)), ContentLength: int64(len(original))}
	h2 := &ClaudeTimestampShadow{result: make(chan timestampShadowResult, 1)}
	h2.result <- timestampShadowResult{signedAt: 1797412984}
	err = h2.Apply(resp2)
	require.Error(t, err)
	restored, _ = io.ReadAll(resp2.Body)
	require.Equal(t, []byte(original), restored)
}
