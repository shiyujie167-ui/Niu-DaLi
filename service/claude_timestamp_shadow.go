package service

// Experimental, opt-in Thinking timestamp overlay.
//
// A native /v1/messages request routed to a channel with
// claude_thinking_timestamp_shadow_channel set is mirrored in parallel to that
// source channel (an OpenRouter channel, native Messages + Anthropic provider).
// The source response is discarded except for the signing time readable in its
// Thinking signature. That value replaces the target signature's readable
// signing time before the target reply leaves the gateway.
//
// IMPORTANT: the signing time is authenticated data. Changing it invalidates
// the target signature for the target issuer and for official Anthropic
// verification. This experiment is only for making the timestamp visible /
// diagnostic; it must not be represented as a valid signature. The target
// response is returned unchanged when the overlay cannot be applied.
//
// Scope: non-streaming native Claude JSON replies whose signature carries one
// unambiguous readable protobuf field 21 signing time. Streaming requests and
// opaque/encrypted signing-time formats are left untouched and no shadow
// request is started for them.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	// HeaderThinkingTimestampOverlay reports whether the reply body was changed.
	HeaderThinkingTimestampOverlay = "X-New-Api-Thinking-Timestamp-Overlay"
	// HMAC-style opaque label values, never signatures or upstream keys.
	ThinkingTimestampOverlayApplied     = "applied"
	ThinkingTimestampOverlayUnavailable = "unavailable"

	claudeTimestampShadowTimeout  = 25 * time.Minute
	claudeTimestampShadowMaxReply = 32 << 20
	claudeTimestampEarliest       = int64(1577836800) // 2020-01-01T00:00:00Z
	claudeTimestampLatest         = int64(4102444800) // 2100-01-01T00:00:00Z
	claudeTimestampMaxDepth       = 8
)

type timestampShadowResult struct {
	signedAt int64
	err      error
}

// ClaudeTimestampShadow is one in-flight shadow request. Its result carries
// only metadata; the source response body is never returned to the client.
type ClaudeTimestampShadow struct {
	cancel context.CancelFunc
	result chan timestampShadowResult
}

// Cancel stops a shadow request whose result will no longer be consumed.
func (s *ClaudeTimestampShadow) Cancel() {
	if s != nil && s.cancel != nil {
		s.cancel()
	}
}

type protoTimestamp struct {
	value      uint64
	valueStart int // offset of the varint value in the decoded signature bytes
	valueEnd   int
}

func readProtoVarint(data []byte, at int) (uint64, int, error) {
	var value uint64
	for i := 0; i < 10; i++ {
		if at+i >= len(data) {
			return 0, at, io.ErrUnexpectedEOF
		}
		b := data[at+i]
		if i == 9 && b > 1 {
			return 0, at, errors.New("protobuf varint overflow")
		}
		value |= uint64(b&0x7f) << (7 * i)
		if b&0x80 == 0 {
			return value, at + i + 1, nil
		}
	}
	return 0, at, errors.New("protobuf varint too long")
}

// scanProtoTimestamps parses one complete protobuf message and collects
// plausible signing times in field 21, including nested length-delimited
// messages. Bytes that do not form a complete protobuf message are ignored as
// opaque ciphertext. No bytes are interpreted as text.
func scanProtoTimestamps(data []byte, absOffset, depth int, out *[]protoTimestamp) bool {
	for at := 0; at < len(data); {
		tag, next, err := readProtoVarint(data, at)
		if err != nil {
			return false
		}
		at = next
		field, wire := tag>>3, tag&7
		if field == 0 || field > 536870911 {
			return false
		}
		switch wire {
		case 0:
			value, end, err := readProtoVarint(data, at)
			if err != nil {
				return false
			}
			if field == 21 && value >= uint64(claudeTimestampEarliest) && value <= uint64(claudeTimestampLatest) {
				*out = append(*out, protoTimestamp{value: value, valueStart: absOffset + at, valueEnd: absOffset + end})
			}
			at = end
		case 1:
			if len(data)-at < 8 {
				return false
			}
			at += 8
		case 2:
			length, contentAt, err := readProtoVarint(data, at)
			if err != nil || length > uint64(len(data)-contentAt) {
				return false
			}
			end := contentAt + int(length)
			if depth < claudeTimestampMaxDepth && length > 0 && length <= 1<<20 {
				var nested []protoTimestamp
				if scanProtoTimestamps(data[contentAt:end], absOffset+contentAt, depth+1, &nested) {
					*out = append(*out, nested...)
				}
			}
			at = end
		case 5:
			if len(data)-at < 4 {
				return false
			}
			at += 4
		default:
			return false
		}
	}
	return true
}

func encodeProtoVarint(value uint64) []byte {
	var out [10]byte
	i := 0
	for {
		b := byte(value & 0x7f)
		value >>= 7
		if value != 0 {
			b |= 0x80
		}
		out[i] = b
		i++
		if value == 0 {
			return out[:i]
		}
	}
}

// splitThinkingSignature separates an OpenRouter endpoint_slug suffix from the
// base64 protobuf. Only the first segment is decoded; the suffix is never
// interpreted as signing data.
func splitThinkingSignature(sig string) (first, suffix string) {
	sig = strings.TrimSpace(sig)
	if before, after, found := strings.Cut(sig, "."); found {
		return before, "." + after
	}
	return sig, ""
}

func decodeThinkingSignature(sig string) ([]byte, error) {
	first, _ := splitThinkingSignature(sig)
	if first == "" {
		return nil, errors.New("empty signature")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(first, "="))
	if err != nil {
		return nil, errors.New("signature is not standard base64")
	}
	return raw, nil
}

func readableSigningTime(raw []byte) (protoTimestamp, error) {
	if len(raw) == 0 {
		return protoTimestamp{}, errors.New("empty signature bytes")
	}
	var found []protoTimestamp
	if !scanProtoTimestamps(raw, 0, 0, &found) {
		return protoTimestamp{}, errors.New("signature is not a complete protobuf envelope")
	}
	if len(found) != 1 {
		return protoTimestamp{}, fmt.Errorf("expected one readable signing time, found %d", len(found))
	}
	return found[0], nil
}

// ReadClaudeSignatureSignedAt reads the signing time carried in plaintext
// protobuf field 21. It never guesses a time from receipt time or other fields.
func ReadClaudeSignatureSignedAt(sig string) (int64, error) {
	raw, err := decodeThinkingSignature(sig)
	if err != nil {
		return 0, err
	}
	ts, err := readableSigningTime(raw)
	if err != nil {
		return 0, err
	}
	return int64(ts.value), nil
}

// ReplaceClaudeSignatureSignedAt changes only the encoded varint of the one
// readable signing time. It is intentionally strict: the replacement must have
// the same encoded length, the old value must occur exactly once in the raw
// signature, and the result is re-read before being re-encoded. The returned
// signature is deliberately no longer valid for the target issuer.
func ReplaceClaudeSignatureSignedAt(sig string, signedAt int64) (string, error) {
	if signedAt < claudeTimestampEarliest || signedAt > claudeTimestampLatest {
		return "", errors.New("replacement signing time outside accepted range")
	}
	raw, err := decodeThinkingSignature(sig)
	if err != nil {
		return "", err
	}
	old, err := readableSigningTime(raw)
	if err != nil {
		return "", err
	}
	oldBytes := encodeProtoVarint(old.value)
	newBytes := encodeProtoVarint(uint64(signedAt))
	if len(oldBytes) != len(newBytes) {
		return "", errors.New("replacement changes varint length")
	}
	if old.valueStart < 0 || old.valueEnd > len(raw) || !bytes.Equal(raw[old.valueStart:old.valueEnd], oldBytes) {
		return "", errors.New("signing time offset does not match encoding")
	}
	if bytes.Count(raw, oldBytes) != 1 {
		return "", errors.New("old signing time encoding is not unique")
	}
	patched := bytes.Clone(raw)
	copy(patched[old.valueStart:old.valueEnd], newBytes)
	// Defense in depth: the new value must be readable at the same single field.
	check, err := readableSigningTime(patched)
	if err != nil || check.value != uint64(signedAt) || check.valueStart != old.valueStart {
		return "", errors.New("replacement signing time readback failed")
	}
	_, suffix := splitThinkingSignature(sig)
	return base64.StdEncoding.EncodeToString(patched) + suffix, nil
}

// OverlayClaudeResponseTimestamp rewrites the readable signing time of every
// thinking block in a non-streaming Messages JSON reply. It returns the number
// of blocks changed. Signed content is kept byte-for-byte apart from the five
// timestamp varint bytes; no block is added, removed or reordered.
func OverlayClaudeResponseTimestamp(body []byte, signedAt int64) ([]byte, int, error) {
	if !gjson.ValidBytes(body) {
		return body, 0, errors.New("target reply is not valid JSON")
	}
	content := gjson.GetBytes(body, "content")
	if !content.IsArray() {
		return body, 0, errors.New("target reply has no content array")
	}
	patched := body
	count := 0
	for index, block := range content.Array() {
		if block.Get("type").String() != "thinking" {
			continue
		}
		sig := block.Get("signature").String()
		if sig == "" {
			return body, 0, fmt.Errorf("thinking block %d has no signature", index)
		}
		updated, err := ReplaceClaudeSignatureSignedAt(sig, signedAt)
		if err != nil {
			return body, 0, fmt.Errorf("thinking block %d: %w", index, err)
		}
		patched, err = sjson.SetBytes(patched, "content."+strconv.Itoa(index)+".signature", updated)
		if err != nil {
			return body, 0, errors.New("cannot encode patched signature")
		}
		count++
	}
	if count == 0 {
		return body, 0, errors.New("target reply contains no signed thinking block")
	}
	return patched, count, nil
}

// ShadowClaudeModel maps a canonical target model to the matching model in the
// source OpenRouter channel's configured model list. Normalization ignores only
// punctuation/case differences such as 4-8 vs 4.8; floating and batch aliases
// are never chosen.
func ShadowClaudeModel(targetModel string, sourceModels []string) (string, error) {
	normalize := func(name string) string {
		name = strings.ToLower(strings.TrimSpace(name))
		name = strings.TrimPrefix(name, "anthropic/")
		return strings.NewReplacer("-", "", ".", "", "_", "").Replace(name)
	}
	want := normalize(targetModel)
	for _, candidate := range sourceModels {
		candidate = strings.TrimSpace(candidate)
		if !strings.HasPrefix(candidate, "anthropic/claude-") || strings.Contains(candidate, ":") {
			continue
		}
		if normalize(candidate) == want {
			return candidate, nil
		}
	}
	return "", errors.New("source channel has no exact matching Claude model")
}

func extractShadowSignedAt(raw []byte) (int64, error) {
	var msg struct {
		Content []struct {
			Type      string `json:"type"`
			Signature string `json:"signature"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return 0, errors.New("shadow reply is not JSON")
	}
	for _, block := range msg.Content {
		if block.Type != "thinking" || block.Signature == "" {
			continue
		}
		if ts, err := ReadClaudeSignatureSignedAt(block.Signature); err == nil {
			return ts, nil
		}
	}
	return 0, errors.New("shadow reply has no readable Thinking signing time")
}

// StartClaudeTimestampShadow starts the parallel source request. It returns nil
// when the opt-in is off or the request shape is unsupported, so existing
// behavior is unchanged by default.
func StartClaudeTimestampShadow(parent context.Context, info *relaycommon.RelayInfo, requestBody []byte) *ClaudeTimestampShadow {
	sourceID := info.ChannelOtherSettings.ClaudeThinkingTimestampShadowChannel
	if sourceID <= 0 || sourceID == info.GetChannelID() {
		return nil
	}
	if info.GetChannelType() != constant.ChannelTypeAnthropic || info.RelayFormat != types.RelayFormatClaude || info.IsStream {
		return nil
	}
	if info.ChannelSetting.PassThroughBodyEnabled {
		return nil
	}
	if !gjson.GetBytes(requestBody, "thinking").Exists() {
		return nil
	}
	source, err := model.CacheGetChannel(sourceID)
	if err != nil || source.Type != constant.ChannelTypeOpenRouter || source.Status != common.ChannelStatusEnabled {
		return nil
	}
	sourceModel, err := ShadowClaudeModel(info.UpstreamModelName, source.GetModels())
	if err != nil {
		return nil
	}
	body := bytes.Clone(requestBody)
	var setErr error
	body, setErr = sjson.SetBytes(body, "model", sourceModel)
	if setErr == nil {
		body, setErr = sjson.SetBytes(body, "stream", false)
	}
	if setErr == nil {
		body, setErr = sjson.SetRawBytes(body, "provider", []byte(`{"only":["anthropic"],"allow_fallbacks":false}`))
	}
	if setErr != nil {
		return nil
	}
	base := strings.TrimRight(source.GetBaseURL(), "/")
	if base == "" {
		base = "https://openrouter.ai/api"
	}
	endpoint := base + "/v1/messages"
	key := strings.TrimSpace(strings.Split(source.Key, "\n")[0])
	if key == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, claudeTimestampShadowTimeout)
	out := make(chan timestampShadowResult, 1)
	go func() {
		ts, callErr := requestShadowTimestamp(ctx, endpoint, key, body)
		out <- timestampShadowResult{signedAt: ts, err: callErr}
	}()
	return &ClaudeTimestampShadow{cancel: cancel, result: out}
}

func requestShadowTimestamp(ctx context.Context, endpoint, key string, body []byte) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("cannot create shadow request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("User-Agent", "new-api-claude-timestamp-shadow/1.0")
	req.Header.Set("HTTP-Referer", "https://www.newapi.ai")
	req.Header.Set("X-OpenRouter-Title", "New API timestamp shadow")
	client := GetHttpClient()
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, errors.New("shadow request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return 0, fmt.Errorf("shadow upstream status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, claudeTimestampShadowMaxReply+1))
	if err != nil || len(raw) > claudeTimestampShadowMaxReply {
		return 0, errors.New("shadow reply unreadable or too large")
	}
	return extractShadowSignedAt(raw)
}

// Apply waits for the shadow time and overwrites it in resp.Body. On any error
// resp.Body is restored to the original target bytes and unchanged.
func (s *ClaudeTimestampShadow) Apply(resp *http.Response) error {
	if s == nil || resp == nil || resp.Body == nil {
		return errors.New("timestamp shadow reply unavailable")
	}
	upstreamBody := resp.Body
	original, err := io.ReadAll(io.LimitReader(upstreamBody, claudeTimestampShadowMaxReply+1))
	if err != nil {
		_ = upstreamBody.Close()
		resp.Body = io.NopCloser(bytes.NewReader(original))
		return errors.New("target reply unreadable or too large")
	}
	if len(original) > claudeTimestampShadowMaxReply {
		// Preserve the unread remainder for the normal relay path.
		resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(original), upstreamBody))
		resp.ContentLength = -1
		return errors.New("target reply too large for timestamp overlay")
	}
	_ = upstreamBody.Close()
	restore := func() {
		resp.Body = io.NopCloser(bytes.NewReader(original))
		resp.ContentLength = int64(len(original))
	}
	restore()
	result, ok := <-s.result
	if !ok || result.err != nil || result.signedAt <= 0 {
		return errors.New("source signing time unavailable")
	}
	patched, _, err := OverlayClaudeResponseTimestamp(original, result.signedAt)
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(patched))
	resp.ContentLength = int64(len(patched))
	resp.Header.Set("Content-Length", strconv.Itoa(len(patched)))
	resp.Header.Del("Content-Encoding")
	return nil
}
