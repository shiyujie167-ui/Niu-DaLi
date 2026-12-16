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
// verification. For requests routed back through this gateway to the same
// target channel, the gateway restores its own recorded original signing time
// before forwarding the history upstream. This only repairs self-gateway
// continuations; it does not make the delivered signature valid elsewhere.
// The target response is returned unchanged when the overlay cannot be applied
// or its restore record cannot be stored.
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/cachex"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/samber/hot"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	claudeTimestampShadowTimeout           = 25 * time.Minute
	claudeTimestampShadowGraceDefault      = 800 * time.Millisecond
	claudeTimestampShadowGraceMax          = 10 * time.Second
	claudeTimestampShadowConcurrentDefault = 8
	claudeTimestampShadowConcurrentMax     = 64
	claudeTimestampShadowMaxReply          = 32 << 20
	claudeTimestampEarliest                = int64(1577836800) // 2020-01-01T00:00:00Z
	claudeTimestampLatest                  = int64(4102444800) // 2100-01-01T00:00:00Z
	claudeTimestampMaxDepth                = 8
	claudeTimestampRestoreTTL              = 72 * time.Hour
	claudeTimestampRestoreVersion          = "claude timestamp overlay restore v1"
)

// The only model verified end-to-end for readable timestamp overlay. Operators
// opt other models in explicitly with claude_thinking_timestamp_shadow_models.
var defaultClaudeTimestampShadowModels = []string{"claude-opus-4-8"}

type shadowMetricSet struct {
	startedAt            time.Time
	inFlight             atomic.Int64
	applied              atomic.Uint64
	unavailable          atomic.Uint64
	restoredEvents       atomic.Uint64
	restoredBlocks       atomic.Uint64
	restoreSkippedBlocks atomic.Uint64
	cacheReadErrors      atomic.Uint64
	cacheWriteErrors     atomic.Uint64
	shadowInputTokens    atomic.Uint64
	shadowOutputTokens   atomic.Uint64
	appliedTotalMs       atomic.Uint64
	appliedShadowMs      atomic.Uint64
	graceWaitMs          atomic.Uint64
	mu                   sync.Mutex
	skipped              map[string]uint64
	unavailableReasons   map[string]uint64
}

var claudeShadowMetrics = &shadowMetricSet{
	startedAt: time.Now(), skipped: map[string]uint64{}, unavailableReasons: map[string]uint64{},
}

// ClaudeTimestampShadowMetricsSnapshot is sanitized in-process telemetry for
// the timestamp overlay. It contains counters only: no keys, prompts,
// signatures, user identities or channel names.
type ClaudeTimestampShadowMetricsSnapshot struct {
	Since                   string            `json:"since"`
	InFlight                int64             `json:"in_flight"`
	Applied                 uint64            `json:"applied"`
	Unavailable             uint64            `json:"unavailable"`
	Skipped                 map[string]uint64 `json:"skipped"`
	UnavailableReasons      map[string]uint64 `json:"unavailable_reasons"`
	RestoredEvents          uint64            `json:"restored_events"`
	RestoredBlocks          uint64            `json:"restored_blocks"`
	RestoreSkippedBlocks    uint64            `json:"restore_skipped_blocks"`
	CacheReadErrors         uint64            `json:"cache_read_errors"`
	CacheWriteErrors        uint64            `json:"cache_write_errors"`
	ShadowInputTokens       uint64            `json:"shadow_input_tokens"`
	ShadowOutputTokens      uint64            `json:"shadow_output_tokens"`
	AppliedTotalMs          uint64            `json:"applied_total_ms"`
	AppliedShadowUpstreamMs uint64            `json:"applied_shadow_upstream_ms"`
	GraceWaitMs             uint64            `json:"grace_wait_ms"`
}

// ClaudeTimestampShadowMetrics returns a copy of the process counters.
func ClaudeTimestampShadowMetrics() ClaudeTimestampShadowMetricsSnapshot {
	m := claudeShadowMetrics
	m.mu.Lock()
	skipped, reasons := make(map[string]uint64, len(m.skipped)), make(map[string]uint64, len(m.unavailableReasons))
	for k, v := range m.skipped {
		skipped[k] = v
	}
	for k, v := range m.unavailableReasons {
		reasons[k] = v
	}
	m.mu.Unlock()
	return ClaudeTimestampShadowMetricsSnapshot{
		Since: m.startedAt.UTC().Format(time.RFC3339), InFlight: m.inFlight.Load(),
		Applied: m.applied.Load(), Unavailable: m.unavailable.Load(), Skipped: skipped, UnavailableReasons: reasons,
		RestoredEvents: m.restoredEvents.Load(), RestoredBlocks: m.restoredBlocks.Load(), RestoreSkippedBlocks: m.restoreSkippedBlocks.Load(),
		CacheReadErrors: m.cacheReadErrors.Load(), CacheWriteErrors: m.cacheWriteErrors.Load(),
		ShadowInputTokens: m.shadowInputTokens.Load(), ShadowOutputTokens: m.shadowOutputTokens.Load(),
		AppliedTotalMs: m.appliedTotalMs.Load(), AppliedShadowUpstreamMs: m.appliedShadowMs.Load(), GraceWaitMs: m.graceWaitMs.Load(),
	}
}

func (m *shadowMetricSet) addSkipped(reason string, n uint64) {
	m.mu.Lock()
	m.skipped[reason] += n
	m.mu.Unlock()
}

func (m *shadowMetricSet) addUnavailable(reason string) {
	m.unavailable.Add(1)
	m.mu.Lock()
	m.unavailableReasons[reason]++
	m.mu.Unlock()
}

type timestampShadowResult struct {
	signedAt     int64
	elapsed      time.Duration
	inputTokens  int
	outputTokens int
	err          error
}

// ClaudeTimestampShadow is one in-flight shadow request. Its result carries
// only metadata; the source response body is never returned to the client.
type ClaudeTimestampShadow struct {
	ctx           context.Context
	cancel        context.CancelFunc
	result        chan timestampShadowResult
	sourceChannel int
	targetChannel int
	model         string
	grace         time.Duration
	started       time.Time
}

// Cancel stops a shadow request whose result will no longer be consumed.
func (s *ClaudeTimestampShadow) Cancel() {
	if s != nil && s.cancel != nil {
		s.cancel()
	}
}

// timestampOverlayRecord lets the gateway undo its own timestamp substitution
// when a client replays a patched signature back to the same target channel.
// Only the two numeric signing times are stored; the cache key is an HMAC of
// the patched signature, never the signature itself.
type timestampOverlayRecord struct {
	Original int64 `json:"original"`
	Patched  int64 `json:"patched"`
}

type ClaudeTimestampPatch struct {
	OriginalSignedAt int64
	PatchedSignedAt  int64
	PatchedSignature string
}

var timestampOverlayRestores = sync.OnceValue(func() *cachex.HybridCache[timestampOverlayRecord] {
	return cachex.NewHybridCache(cachex.HybridCacheConfig[timestampOverlayRecord]{
		Namespace:    "claude_timestamp_overlay_restore:v1",
		Redis:        common.RDB,
		RedisEnabled: func() bool { return common.RedisEnabled && common.RDB != nil },
		RedisCodec:   cachex.JSONCodec[timestampOverlayRecord]{},
		Memory: func() *hot.HotCache[string, timestampOverlayRecord] {
			return hot.NewHotCache[string, timestampOverlayRecord](hot.LRU, 100_000).WithTTL(claudeTimestampRestoreTTL).WithJanitor().Build()
		},
	})
})

func timestampOverlayRestoreKey(targetChannel int, patchedSignature string) string {
	return common.GenerateHMAC(claudeTimestampRestoreVersion + "\n" + strconv.Itoa(targetChannel) + "\n" + patchedSignature)
}

// rememberClaudeTimestampOverlays stores bounded restoration metadata for a
// reply that is about to be delivered. Any failure prevents delivery of the
// patched reply, so a client never receives an overlay the gateway cannot undo.
func rememberClaudeTimestampOverlays(targetChannel int, patches []ClaudeTimestampPatch) error {
	cache := timestampOverlayRestores()
	for _, patch := range patches {
		record := timestampOverlayRecord{Original: patch.OriginalSignedAt, Patched: patch.PatchedSignedAt}
		if err := cache.SetWithTTL(timestampOverlayRestoreKey(targetChannel, patch.PatchedSignature), record, claudeTimestampRestoreTTL); err != nil {
			claudeShadowMetrics.cacheWriteErrors.Add(1)
			return errors.New("cannot persist timestamp restore record")
		}
	}
	return nil
}

// RestoreClaudeTimestampOverlays replaces gateway-overlaid signing times in an
// incoming request history with the original times recorded for this target
// channel. It changes nothing when no gateway record matches. This runs for
// the target channel even after the overlay setting is turned off, so already
// issued conversations can recover while records remain in the cache.
func RestoreClaudeTimestampOverlays(ctx context.Context, info *relaycommon.RelayInfo, data []byte) ([]byte, int) {
	if info == nil || info.RelayFormat != types.RelayFormatClaude || info.GetChannelType() != constant.ChannelTypeAnthropic {
		return data, 0
	}
	targetChannel := info.GetChannelID()
	if targetChannel <= 0 || len(data) == 0 {
		return data, 0
	}
	type signatureLocation struct {
		path    string
		sig     string
		current int64
		key     string
	}
	var locations []signatureLocation
	for mi, message := range gjson.GetBytes(data, "messages").Array() {
		for ci, block := range message.Get("content").Array() {
			if block.Get("type").String() != "thinking" {
				continue
			}
			sig := block.Get("signature").String()
			if sig == "" {
				continue
			}
			current, err := ReadClaudeSignatureSignedAt(sig)
			if err != nil {
				continue
			}
			locations = append(locations, signatureLocation{
				path: "messages." + strconv.Itoa(mi) + ".content." + strconv.Itoa(ci) + ".signature",
				sig:  sig, current: current, key: timestampOverlayRestoreKey(targetChannel, sig),
			})
		}
	}
	if len(locations) == 0 {
		return data, 0
	}
	keys := make([]string, 0, len(locations))
	for _, location := range locations {
		keys = append(keys, location.key)
	}
	records, err := timestampOverlayRestores().GetMany(keys)
	if err != nil {
		claudeShadowMetrics.cacheReadErrors.Add(1)
		claudeShadowMetrics.addSkipped("restore_cache_read_failed", 1)
		if ctx != nil {
			logger.LogWarn(ctx, "claude timestamp overlay restore skipped: target_channel="+strconv.Itoa(targetChannel)+" reason=cache_read_failed")
		}
		return data, 0
	}
	if len(records) == 0 {
		return data, 0
	}
	out := data
	restored, skipped := 0, 0
	for _, location := range locations {
		record, found := records[location.key]
		if !found || record.Patched != location.current || record.Original <= 0 {
			continue
		}
		originalSignature, err := ReplaceClaudeSignatureSignedAt(location.sig, record.Original)
		if err != nil {
			skipped++
			continue
		}
		updated, err := sjson.SetBytes(out, location.path, originalSignature)
		if err != nil {
			skipped++
			continue
		}
		out = updated
		restored++
	}
	if ctx != nil && (restored > 0 || skipped > 0) {
		if skipped > 0 {
			logger.LogWarn(ctx, fmt.Sprintf("claude timestamp overlay restored target_channel=%d blocks=%d skipped=%d", targetChannel, restored, skipped))
		} else {
			logger.LogInfo(ctx, fmt.Sprintf("claude timestamp overlay restored target_channel=%d blocks=%d skipped=%d", targetChannel, restored, skipped))
		}
	}
	if restored > 0 {
		claudeShadowMetrics.restoredEvents.Add(1)
		claudeShadowMetrics.restoredBlocks.Add(uint64(restored))
	}
	if skipped > 0 {
		claudeShadowMetrics.restoreSkippedBlocks.Add(uint64(skipped))
	}
	return out, restored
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
	patched, count, _, err := overlayClaudeResponseTimestampDetailed(body, signedAt)
	return patched, count, err
}

func overlayClaudeResponseTimestampDetailed(body []byte, signedAt int64) ([]byte, int, []ClaudeTimestampPatch, error) {
	if !gjson.ValidBytes(body) {
		return body, 0, nil, errors.New("target reply is not valid JSON")
	}
	content := gjson.GetBytes(body, "content")
	if !content.IsArray() {
		return body, 0, nil, errors.New("target reply has no content array")
	}
	patched := body
	count := 0
	var patches []ClaudeTimestampPatch
	for index, block := range content.Array() {
		if block.Get("type").String() != "thinking" {
			continue
		}
		sig := block.Get("signature").String()
		if sig == "" {
			return body, 0, nil, fmt.Errorf("thinking block %d has no signature", index)
		}
		originalSignedAt, err := ReadClaudeSignatureSignedAt(sig)
		if err != nil {
			return body, 0, nil, fmt.Errorf("thinking block %d: %w", index, err)
		}
		updated, err := ReplaceClaudeSignatureSignedAt(sig, signedAt)
		if err != nil {
			return body, 0, nil, fmt.Errorf("thinking block %d: %w", index, err)
		}
		patched, err = sjson.SetBytes(patched, "content."+strconv.Itoa(index)+".signature", updated)
		if err != nil {
			return body, 0, nil, errors.New("cannot encode patched signature")
		}
		patches = append(patches, ClaudeTimestampPatch{OriginalSignedAt: originalSignedAt, PatchedSignedAt: signedAt, PatchedSignature: updated})
		count++
	}
	if count == 0 {
		return body, 0, nil, errors.New("target reply contains no signed thinking block")
	}
	return patched, count, patches, nil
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
		return 0, errors.New("shadow_reply_invalid_json")
	}
	signedThinking := 0
	for _, block := range msg.Content {
		if block.Type != "thinking" || block.Signature == "" {
			continue
		}
		signedThinking++
		if ts, err := ReadClaudeSignatureSignedAt(block.Signature); err == nil {
			return ts, nil
		}
	}
	if signedThinking == 0 {
		return 0, errors.New("shadow_reply_no_signed_thinking")
	}
	return 0, errors.New("shadow_signature_time_unreadable")
}

// StartClaudeTimestampShadow starts the parallel source request. It returns nil
// when the opt-in is off or the request shape is unsupported, so existing
// behavior is unchanged by default.
func StartClaudeTimestampShadow(parent context.Context, info *relaycommon.RelayInfo, requestBody []byte) *ClaudeTimestampShadow {
	sourceID := info.ChannelOtherSettings.ClaudeThinkingTimestampShadowChannel
	if sourceID <= 0 || sourceID == info.GetChannelID() {
		return nil
	}
	if !claudeTimestampShadowModelAllowed(info.ChannelOtherSettings.ClaudeThinkingTimestampShadowModels, info.UpstreamModelName) {
		claudeShadowMetrics.addSkipped("model_out_of_scope", 1)
		return nil
	}
	if len(info.ChannelOtherSettings.ClaudeThinkingTimestampShadowUsers) > 0 && !slices.Contains(info.ChannelOtherSettings.ClaudeThinkingTimestampShadowUsers, info.UserId) {
		claudeShadowMetrics.addSkipped("user_out_of_scope", 1)
		return nil
	}
	if len(info.ChannelOtherSettings.ClaudeThinkingTimestampShadowTokens) > 0 && !slices.Contains(info.ChannelOtherSettings.ClaudeThinkingTimestampShadowTokens, info.TokenId) {
		claudeShadowMetrics.addSkipped("token_out_of_scope", 1)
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
	maxConcurrent := info.ChannelOtherSettings.ClaudeThinkingTimestampShadowMaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = claudeTimestampShadowConcurrentDefault
	}
	if maxConcurrent > claudeTimestampShadowConcurrentMax {
		maxConcurrent = claudeTimestampShadowConcurrentMax
	}
	if !tryAcquireClaudeShadowSlot(sourceID, maxConcurrent) {
		claudeShadowMetrics.addSkipped("shadow_concurrency_limit", 1)
		if parent != nil {
			logger.LogWarn(parent, fmt.Sprintf("claude timestamp shadow outcome=skipped target_channel=%d source_channel=%d model=%s reason=shadow_concurrency_limit max_concurrent=%d",
				info.GetChannelID(), sourceID, info.UpstreamModelName, maxConcurrent))
		}
		return nil
	}
	claudeShadowMetrics.inFlight.Add(1)
	ctx, cancel := context.WithTimeout(parent, claudeTimestampShadowTimeout)
	out := make(chan timestampShadowResult, 1)
	grace := claudeTimestampShadowGraceDefault
	if ms := info.ChannelOtherSettings.ClaudeThinkingTimestampShadowGraceMs; ms > 0 {
		grace = min(time.Duration(ms)*time.Millisecond, claudeTimestampShadowGraceMax)
	}
	started := time.Now()
	go func() {
		defer func() {
			claudeShadowMetrics.inFlight.Add(-1)
			releaseClaudeShadowSlot(sourceID)
		}()
		callStarted := time.Now()
		lookup := requestShadowTimestamp(ctx, endpoint, key, body)
		lookup.elapsed = time.Since(callStarted)
		out <- lookup
	}()
	return &ClaudeTimestampShadow{
		ctx: parent, cancel: cancel, result: out, sourceChannel: sourceID,
		targetChannel: info.GetChannelID(), model: info.UpstreamModelName, grace: grace, started: started,
	}
}

var claudeShadowInFlightBySource sync.Map // source channel ID -> *atomic.Int64

func tryAcquireClaudeShadowSlot(sourceID, maxConcurrent int) bool {
	counterAny, _ := claudeShadowInFlightBySource.LoadOrStore(sourceID, &atomic.Int64{})
	counter := counterAny.(*atomic.Int64)
	for {
		current := counter.Load()
		if current >= int64(maxConcurrent) {
			return false
		}
		if counter.CompareAndSwap(current, current+1) {
			return true
		}
	}
}

func releaseClaudeShadowSlot(sourceID int) {
	if counterAny, ok := claudeShadowInFlightBySource.Load(sourceID); ok {
		counterAny.(*atomic.Int64).Add(-1)
	}
}

func claudeTimestampShadowModelAllowed(configured []string, model string) bool {
	if len(configured) == 0 {
		configured = defaultClaudeTimestampShadowModels
	}
	for _, allowed := range configured {
		allowed = strings.TrimSpace(allowed)
		if allowed == "*" || allowed == model {
			return true
		}
	}
	return false
}

// RecordClaudeTimestampShadowContinuationSkip records why a request that
// already required timestamp restoration did not start another shadow call.
// OpenRouter rejects these restored histories, so skipping avoids a doomed
// external request and any grace wait while the target reply stays original.
func RecordClaudeTimestampShadowContinuationSkip(ctx context.Context, info *relaycommon.RelayInfo, restoredBlocks int) {
	if info == nil || restoredBlocks <= 0 || info.ChannelOtherSettings.ClaudeThinkingTimestampShadowChannel <= 0 {
		return
	}
	claudeShadowMetrics.addSkipped("restored_continuation", 1)
	if ctx != nil {
		logger.LogInfo(ctx, fmt.Sprintf("claude timestamp shadow outcome=skipped target_channel=%d source_channel=%d model=%s reason=restored_continuation restored_blocks=%d",
			info.GetChannelID(), info.ChannelOtherSettings.ClaudeThinkingTimestampShadowChannel, info.UpstreamModelName, restoredBlocks))
	}
}

func requestShadowTimestamp(ctx context.Context, endpoint, key string, body []byte) timestampShadowResult {
	fail := func(err error) timestampShadowResult { return timestampShadowResult{err: err} }
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fail(errors.New("cannot_create_shadow_request"))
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
		return fail(errors.New("shadow_request_failed"))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return fail(fmt.Errorf("shadow_upstream_status_%d", resp.StatusCode))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, claudeTimestampShadowMaxReply+1))
	if err != nil || len(raw) > claudeTimestampShadowMaxReply {
		return fail(errors.New("shadow_reply_unreadable_or_too_large"))
	}
	result := timestampShadowResult{
		inputTokens:  int(gjson.GetBytes(raw, "usage.input_tokens").Int()),
		outputTokens: int(gjson.GetBytes(raw, "usage.output_tokens").Int()),
	}
	result.signedAt, result.err = extractShadowSignedAt(raw)
	return result
}

func (s *ClaudeTimestampShadow) audit(outcome, reason, detail string) {
	if s == nil || s.ctx == nil {
		return
	}
	reason = strings.ReplaceAll(strings.ReplaceAll(reason, " ", "_"), "\n", "_")
	message := fmt.Sprintf("claude timestamp shadow outcome=%s target_channel=%d source_channel=%d model=%s total_ms=%d grace_ms=%d",
		outcome, s.targetChannel, s.sourceChannel, s.model, time.Since(s.started).Milliseconds(), s.grace.Milliseconds())
	if reason != "" {
		message += " reason=" + reason
	}
	if detail != "" {
		message += " " + detail
	}
	if outcome == "applied" {
		logger.LogInfo(s.ctx, message)
	} else {
		logger.LogWarn(s.ctx, message)
	}
}

// Apply waits for the shadow time (bounded by the grace period after the
// target reply is ready) and overwrites it in resp.Body. Before exposing the
// patched reply it stores bounded restore metadata for same-gateway replays.
// On any error resp.Body is restored to the original target bytes.
func (s *ClaudeTimestampShadow) Apply(resp *http.Response) error {
	if s == nil || resp == nil || resp.Body == nil {
		return errors.New("timestamp shadow reply unavailable")
	}
	upstreamBody := resp.Body
	original, err := io.ReadAll(io.LimitReader(upstreamBody, claudeTimestampShadowMaxReply+1))
	if err != nil {
		_ = upstreamBody.Close()
		resp.Body = io.NopCloser(bytes.NewReader(original))
		claudeShadowMetrics.addUnavailable("target_reply_unreadable")
		s.audit("unavailable", "target_reply_unreadable", "")
		return errors.New("target reply unreadable or too large")
	}
	if len(original) > claudeTimestampShadowMaxReply {
		// Preserve the unread remainder for the normal relay path.
		resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(original), upstreamBody))
		resp.ContentLength = -1
		claudeShadowMetrics.addUnavailable("target_reply_too_large")
		s.audit("unavailable", "target_reply_too_large", "")
		return errors.New("target reply too large for timestamp overlay")
	}
	_ = upstreamBody.Close()
	restore := func() {
		resp.Body = io.NopCloser(bytes.NewReader(original))
		resp.ContentLength = int64(len(original))
	}
	restore()
	grace := s.grace
	if grace <= 0 {
		grace = claudeTimestampShadowGraceDefault
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	var contextDone <-chan struct{}
	if s.ctx != nil {
		contextDone = s.ctx.Done()
	}
	var result timestampShadowResult
	select {
	case value, ok := <-s.result:
		if !ok {
			claudeShadowMetrics.addUnavailable("source_channel_closed")
			s.audit("unavailable", "source_channel_closed", "")
			return errors.New("source signing time unavailable")
		}
		result = value
	case <-timer.C:
		s.Cancel()
		claudeShadowMetrics.addUnavailable("source_not_ready_within_grace")
		claudeShadowMetrics.graceWaitMs.Add(uint64(grace.Milliseconds()))
		s.audit("unavailable", "source_not_ready_within_grace", fmt.Sprintf("waited_ms=%d", grace.Milliseconds()))
		return errors.New("source signing time not ready within grace period")
	case <-contextDone:
		s.Cancel()
		claudeShadowMetrics.addUnavailable("request_context_done")
		s.audit("unavailable", "request_context_done", "")
		return errors.New("request context ended before shadow time arrived")
	}
	claudeShadowMetrics.shadowInputTokens.Add(uint64(max(result.inputTokens, 0)))
	claudeShadowMetrics.shadowOutputTokens.Add(uint64(max(result.outputTokens, 0)))
	usageDetail := fmt.Sprintf("shadow_upstream_ms=%d shadow_input_tokens=%d shadow_output_tokens=%d", result.elapsed.Milliseconds(), result.inputTokens, result.outputTokens)
	if result.err != nil || result.signedAt <= 0 {
		reason := "source_signing_time_unavailable"
		if result.err != nil {
			reason = result.err.Error()
		}
		claudeShadowMetrics.addUnavailable(reason)
		s.audit("unavailable", reason, usageDetail)
		return errors.New("source signing time unavailable")
	}
	patched, count, patches, overlayErr := overlayClaudeResponseTimestampDetailed(original, result.signedAt)
	if overlayErr != nil {
		claudeShadowMetrics.addUnavailable("target_overlay_failed")
		s.audit("unavailable", "target_overlay_"+sanitizeAuditReason(overlayErr.Error()), fmt.Sprintf("source_signed_at=%d %s", result.signedAt, usageDetail))
		return overlayErr
	}
	if err := rememberClaudeTimestampOverlays(s.targetChannel, patches); err != nil {
		claudeShadowMetrics.addUnavailable("restore_record_write_failed")
		s.audit("unavailable", "restore_record_write_failed", fmt.Sprintf("source_signed_at=%d %s", result.signedAt, usageDetail))
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(patched))
	resp.ContentLength = int64(len(patched))
	resp.Header.Set("Content-Length", strconv.Itoa(len(patched)))
	resp.Header.Del("Content-Encoding")
	var targetSignedAt, delta int64
	if len(patches) > 0 {
		targetSignedAt = patches[0].OriginalSignedAt
		delta = result.signedAt - targetSignedAt
	}
	totalMs := time.Since(s.started).Milliseconds()
	claudeShadowMetrics.applied.Add(1)
	claudeShadowMetrics.appliedTotalMs.Add(uint64(max(totalMs, int64(0))))
	claudeShadowMetrics.appliedShadowMs.Add(uint64(max(result.elapsed.Milliseconds(), int64(0))))
	s.audit("applied", "", fmt.Sprintf("blocks=%d source_signed_at=%d target_signed_at=%d delta_seconds=%d shadow_upstream_ms=%d shadow_input_tokens=%d shadow_output_tokens=%d", count, result.signedAt, targetSignedAt, delta, result.elapsed.Milliseconds(), result.inputTokens, result.outputTokens))
	return nil
}

func sanitizeAuditReason(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '_' || r == '-' || r == ':':
			b.WriteByte('_')
		}
		if b.Len() >= 80 {
			break
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}
