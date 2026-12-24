package common

import (
	"bytes"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

var (
	upstreamURLPattern = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'<>]+`)
	upstreamIPPattern  = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?\b`)
	// Only hostnames ending in a common top-level domain count, so dotted
	// parameter paths such as messages.content stay readable.
	upstreamHostPattern = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:com|cn|net|org|io|ai|dev|app|cloud|co|me|info|top|xyz|tech|site|vip|cc|tv|hk|tw|jp|sg|us|uk|de|ru|online|shop|ink|work|pro|ltd|link|run|so|sh|im|fun|asia|biz)(?::\d{1,5})?\b`)

	// An address of Anthropic itself, with or without a scheme.
	claudeAddressPattern = regexp.MustCompile(`(?i)^(?:https?://)?(?:[a-z0-9-]+\.)*(?:anthropic|claude)\.com(?:[/?#]|$)`)

	// What an upstream says about the gateway's own account there: its balance,
	// its group, its key and the pool of accounts, channels or shops behind it.
	// These are phrases rather than words where the word could also be a field
	// of the client's request, such as a tool parameter named "balance".
	upstreamAccountPattern = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`\b(?:insufficient|not enough)[ _](?:[a-z]+[ _]){0,2}(?:balance|quota|credits?|funds)\b`,
		`\b(?:balance|quota|credits?)(?: is| are)? (?:not enough|insufficient|too low|exhausted|exceeded)\b`,
		`\bexceeded your current quota\b|\bremaining quota\b|\bpayment required\b`,
		`\bno (?:available|healthy) (?:[a-z]+ ){0,3}(?:accounts?|channels?)\b|\ball available accounts\b`,
		`\b(?:this|your|upstream|configured|chatgpt) account\b|\bfor account\b|\baccount (?:lacks|project|eligibility)\b|\byour project\b`,
		`\b(?:under|access|upstream|any|in this|for this) group\b`,
		`\bapi[ -]key\b|\binvalid token\b|\bpermission denied on resource\b`,
		`\borganization has been disabled\b|\bfor this organization\b`,
		`额度|余额不足|账户余额|欠费|充值|分组|渠道|账号|商家|号池|无可用token|无效的令牌|令牌(?:无效|已|状态|路由)`,
	}, "|"))

	// An error that starts with a field of the request, such as
	// "tools.0.name: ...", may quote anything the client wrote there.
	requestFieldErrorPattern = regexp.MustCompile(`^(?:status_code=\d+, )?[a-z_]+(?:[.\[][^\s:]+)+: `)

	// Every relay an error passes may append its own request ID; see
	// MessageWithRequestId.
	relayRequestIdSuffix = regexp.MustCompile(`(?i)(?:\s*\(request id: [^()]*\))+\s*$`)

	// Second-level labels of public suffixes such as com.cn or co.uk.
	secondLevelSuffixes = []string{"com", "net", "org", "gov", "edu", "co", "ac"}
)

// IsUpstreamAccountError reports whether an upstream error is about the
// gateway's own account at the upstream rather than the client's request. The
// client can do nothing about it, and its text names the upstream's groups and
// balance, so a client gets PublicRelayFailureMessage instead. message must come
// from an upstream: the gateway writes the same words about the client's own
// group and balance.
func IsUpstreamAccountError(status int, message string) bool {
	if status == http.StatusUnauthorized || status == http.StatusPaymentRequired {
		return true
	}
	return upstreamAccountPattern.MatchString(message) && !requestFieldErrorPattern.MatchString(message)
}

// PublicUpstreamAccountStatus is the status a client gets for an upstream error
// about the gateway's account: a 4xx would blame the client for it.
func PublicUpstreamAccountStatus(status int) int {
	if status < http.StatusInternalServerError && status != http.StatusTooManyRequests {
		return http.StatusInternalServerError
	}
	return status
}

// TrimRelayRequestIds removes the request IDs that the relays an error passed
// appended to its message.
func TrimRelayRequestIds(message string) string {
	return relayRequestIdSuffix.ReplaceAllString(message, "")
}

// HideUpstreamAccountErrors replaces the errors in an upstream event that are
// about the gateway's account there; see IsUpstreamAccountError. data must come
// from an upstream.
func HideUpstreamAccountErrors(data []byte, requestID string) []byte {
	if !bytes.Contains(data, []byte("error")) || !gjson.ValidBytes(data) {
		return data
	}
	for _, prefix := range []string{"", "response."} {
		path := upstreamErrorMessagePath(data, prefix)
		if path == "" {
			continue
		}
		message := gjson.GetBytes(data, path).String()
		if !IsUpstreamAccountError(0, message) {
			if trimmed := TrimRelayRequestIds(message); trimmed != message {
				if clean, err := sjson.SetBytes(data, path, trimmed); err == nil {
					data = clean
				}
			}
			continue
		}
		// The code and parameter of the error tell as much as its message.
		public := map[string]any{path: PublicRelayFailureMessage(requestID), prefix + "code": "upstream_error"}
		if gjson.GetBytes(data, prefix+"error").IsObject() {
			public = map[string]any{prefix + "error": map[string]any{"type": "api_error", "code": "upstream_error", "message": PublicRelayFailureMessage(requestID)}}
		}
		for field, value := range public {
			if clean, err := sjson.SetBytes(data, field, value); err == nil {
				data = clean
			}
		}
	}
	return data
}

// upstreamErrorMessagePath locates the message of the error envelope under
// prefix in an upstream JSON document: an "error" object or string, or the flat
// "message" of Responses error events. It is empty without such a message.
func upstreamErrorMessagePath(data []byte, prefix string) string {
	upstreamError := gjson.GetBytes(data, prefix+"error")
	path := prefix + "error.message"
	switch {
	case upstreamError.Type == gjson.String:
		path = prefix + "error"
	case upstreamError.IsObject():
	case strings.Contains(gjson.GetBytes(data, prefix+"type").String(), "error"):
		path = prefix + "message"
	default:
		return ""
	}
	if gjson.GetBytes(data, path).Type != gjson.String {
		return ""
	}
	return path
}

// UpstreamErrorPrivacy decides what of an upstream error a client may see under
// error pass-through. What leads a client to the upstream stays private: its
// addresses, its name and, in the events of a stream, its errors about the
// gateway's account there. Everything else, including the client's own
// parameters, is returned as the upstream wrote it.
type UpstreamErrorPrivacy struct {
	// Hosts are upstream hosts, masked wherever they appear, together with the
	// name each one goes by.
	Hosts []string
	// RequestBody returns what the client sent. An address found there is the
	// client's own and stays readable. It is called only when an error contains
	// an address.
	RequestBody func() []byte
	// KeepClaudeHosts leaves the public addresses of Anthropic readable: its
	// errors link to its documentation.
	KeepClaudeHosts bool
	// GatewayError marks the event the gateway itself ends a stream with. What
	// it says about a group or a balance concerns the client's own.
	GatewayError bool

	body       []byte
	bodyLoaded bool
}

// NewUpstreamErrorPrivacy describes the upstream of the request in c: its
// channel host and the client's request body.
func NewUpstreamErrorPrivacy(c *gin.Context) *UpstreamErrorPrivacy {
	privacy := &UpstreamErrorPrivacy{
		RequestBody: func() []byte {
			storage, err := GetBodyStorage(c)
			if err != nil {
				return nil
			}
			body, err := storage.Bytes()
			if err != nil {
				return nil
			}
			return body
		},
	}
	settings, _ := GetContextKeyType[dto.ChannelOtherSettings](c, constant.ContextKeyChannelOtherSetting)
	privacy.KeepClaudeHosts = settings.ClaudeErrorPassthrough
	if baseURL, err := url.Parse(GetContextKeyString(c, constant.ContextKeyChannelBaseUrl)); err == nil && baseURL.Hostname() != "" {
		privacy.Hosts = []string{baseURL.Hostname()}
	}
	return privacy
}

// upstreamName returns the name an upstream goes by: the label of its host in
// front of the public suffix, such as "relayhub" for api.relayhub.net. Upstream
// errors often name themselves ("a server-verified RelayHub file"), and the name
// leads a client to the upstream as surely as its address. The hosts new-api
// presets for channel types are official providers and have no secret name.
// Labels shorter than five letters are left alone: they read like ordinary
// words ("chat", "data") and masking them would garble the message.
func upstreamName(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || net.ParseIP(host) != nil || isPresetUpstreamHost(host) {
		return ""
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return ""
	}
	labels = labels[:len(labels)-1]
	if len(labels) >= 2 && slices.Contains(secondLevelSuffixes, labels[len(labels)-1]) {
		labels = labels[:len(labels)-1]
	}
	name := labels[len(labels)-1]
	if len(name) < 5 {
		return ""
	}
	return name
}

// MaskAddresses masks the upstream's hosts, every URL, IP address or hostname
// in message that the client did not send itself, and the upstream's names in
// any letter case.
func (p *UpstreamErrorPrivacy) MaskAddresses(message string) string {
	for _, host := range p.Hosts {
		if host != "" {
			message = strings.ReplaceAll(message, host, "***")
		}
	}
	for _, pattern := range []*regexp.Regexp{upstreamURLPattern, upstreamIPPattern, upstreamHostPattern} {
		message = pattern.ReplaceAllStringFunc(message, func(address string) string {
			if p.sentByClient(address) || (p.KeepClaudeHosts && claudeAddressPattern.MatchString(address)) {
				return address
			}
			if scheme, _, ok := strings.Cut(address, "://"); ok {
				return scheme + "://***"
			}
			return "***"
		})
	}
	// Names go last, so that an address carrying a name is masked whole above.
	for _, host := range p.Hosts {
		if name := upstreamName(host); name != "" {
			message = regexp.MustCompile(`(?i)`+regexp.QuoteMeta(name)).ReplaceAllString(message, "***")
		}
	}
	return message
}

func (p *UpstreamErrorPrivacy) sentByClient(address string) bool {
	if !p.bodyLoaded {
		p.bodyLoaded = true
		if p.RequestBody != nil {
			p.body = p.RequestBody()
		}
	}
	// JSON encoders may escape the slashes of a URL the client sent.
	return len(p.body) > 0 && (bytes.Contains(p.body, []byte(address)) || bytes.Contains(p.body, []byte(strings.ReplaceAll(address, "/", `\/`))))
}

// filterJSON masks the upstream's addresses and names in the error envelopes
// of an upstream JSON document; see upstreamErrorMessagePath.
func (p *UpstreamErrorPrivacy) filterJSON(data []byte) []byte {
	for _, prefix := range []string{"", "response."} {
		path := upstreamErrorMessagePath(data, prefix)
		if path == "" {
			continue
		}
		message := gjson.GetBytes(data, path)
		public := p.MaskAddresses(message.String())
		if public == message.String() {
			continue
		}
		if clean, err := sjson.SetBytes(data, path, public); err == nil {
			data = clean
		}
	}
	return data
}

// PassthroughErrorText is the client copy of a non-JSON upstream error body.
func (p *UpstreamErrorPrivacy) PassthroughErrorText(body []byte) []byte {
	return []byte(p.MaskAddresses(string(body)))
}

// RelayErrorPassthroughHeader overrides RelayErrorPassthrough for one request.
// "true" forwards upstream errors verbatim, "false" restores the privacy
// template. Unset or unparsable values fall back to the global setting.
const RelayErrorPassthroughHeader = "X-Error-Passthrough"

// RelayErrorPassthroughNoHeader is the inverted spelling of the same switch:
// operators ask for it as "X-Error-No", where true means "do not hand the
// upstream error back". Its default (absent/false) therefore matches the
// pass-through default. Unlike the header above, this one is negative, so the
// parsed value is inverted before use.
const RelayErrorPassthroughNoHeader = "X-Error-No"

// RelayErrorPassthroughFor resolves the effective error pass-through mode for a
// request. getHeader is called with the two header names above; passing nil
// reads the global setting only.
func RelayErrorPassthroughFor(getHeader func(string) string) bool {
	if getHeader != nil {
		if value, ok := parseOptionalBool(getHeader(RelayErrorPassthroughHeader)); ok {
			return value
		}
		if value, ok := parseOptionalBool(getHeader(RelayErrorPassthroughNoHeader)); ok {
			return !value
		}
	}
	return RelayErrorPassthrough
}

// parseOptionalBool reports a recognised boolean and whether the value carried
// one. An unknown value is ignored rather than treated as false, so a typo
// cannot silently turn error redaction back on.
func parseOptionalBool(value string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "t", "true", "yes", "on":
		return true, true
	case "0", "f", "false", "no", "off":
		return false, true
	}
	return false, false
}

// PublicRelayFailureMessage keeps upstream diagnostics out of client responses.
func PublicRelayFailureMessage(requestID string) string {
	return MessageWithRequestId("The model request failed. Contact support with the request ID.", requestID)
}

// PublicRelayJSON removes routing/accounting provenance from a client copy.
// Only protocol envelopes are inspected: generated text, tool arguments, image
// data and user metadata must never be traversed or rewritten. Callers retain
// the original upstream bytes for usage accounting and server-side diagnostics.
//
// When redactErrors is set, upstream failure text is replaced as well; when it
// is clear only gateway provenance is removed. See PassthroughRelayJSON for the
// pass-through contract.
func PublicRelayJSON(data []byte, requestID string, redactErrors bool) []byte {
	return publicRelayJSON(data, requestID, redactErrors, redactErrors)
}

// PassthroughRelayJSON is PublicRelayJSON for relay error pass-through. It
// strips gateway provenance (channel names, upstream URLs, cost fields) and
// keeps upstream error codes and messages, so a client can act on the
// upstream's own diagnosis. privacy, when set, masks upstream addresses and
// names in the messages.
func PassthroughRelayJSON(data []byte, privacy *UpstreamErrorPrivacy) []byte {
	data = publicRelayJSON(data, "", false, false)
	if privacy == nil || !gjson.ValidBytes(data) {
		return data
	}
	return privacy.filterJSON(data)
}

func publicRelayJSON(data []byte, requestID string, redactErrors, redactFailureFields bool) []byte {
	if !gjson.ValidBytes(data) {
		return data
	}
	if gjson.ParseBytes(data).IsArray() {
		items := gjson.ParseBytes(data).Array()
		public := make([]RawMessage, len(items))
		for i, item := range items {
			public[i] = publicRelayJSON([]byte(item.Raw), requestID, redactErrors, redactFailureFields)
		}
		if clean, err := Marshal(public); err == nil {
			return clean
		}
		return data
	}
	prefixes := []string{"", "response.", "message."}
	if gjson.GetBytes(data, "data.task_id").Exists() {
		prefixes = append(prefixes, "data.")
	}
	for _, prefix := range prefixes {
		for _, key := range []string{"system_fingerprint", "usage_source", "usage_semantic", "upstream", "upstream_url", "upstream_request_id", "trace_id", "request_id", "provider_metadata", "provider", "provider_name", "channel_id", "channel_name", "usage.usage_source", "usage.usage_semantic", "usage.billing_usage", "usage.cost", "usage.cost_details", "usageMetadata.usage_source", "usageMetadata.usage_semantic", "usageMetadata.provider"} {
			path := prefix + key
			if !gjson.GetBytes(data, path).Exists() {
				continue
			}
			if clean, err := sjson.DeleteBytes(data, path); err == nil {
				data = clean
			}
		}
	}
	if redactFailureFields {
		for _, prefix := range prefixes {
			for _, field := range []string{"fail_reason", "failReason", "failure_reason", "error_message"} {
				value := gjson.GetBytes(data, prefix+field)
				if !value.Exists() || value.Type == gjson.Null || value.Raw == `""` {
					continue
				}
				if clean, err := sjson.SetBytes(data, prefix+field, PublicRelayFailureMessage(requestID)); err == nil {
					data = clean
				}
			}
		}
	}

	if !redactErrors {
		return data
	}
	// Upstream failures can contain URLs, credentials, HTML and provider names.
	// Keep the protocol's error shape and correlation IDs, not its diagnostic text.
	for _, prefix := range []string{"", "response."} {
		path := prefix + "error"
		upstreamError := gjson.GetBytes(data, path)
		eventType := gjson.GetBytes(data, prefix+"type").String()
		if !strings.Contains(eventType, "error") && (!upstreamError.Exists() || upstreamError.Type == gjson.Null || upstreamError.Raw == `""` || upstreamError.Raw == `{}`) {
			continue
		}
		if !upstreamError.Exists() && eventType != "error" && eventType != "upstream_error" {
			continue
		}
		message := PublicRelayFailureMessage(requestID)
		code := "upstream_error"
		// These protocol codes drive client retry/cancellation behavior.
		switch candidate := upstreamError.Get("code").String(); candidate {
		case "invalid_input", "server_error", "invalid_request", "invalid_request_error", "access_denied", "insufficient_quota", "insufficient_user_quota", "rate_limit_exceeded", "response_not_found", "response_not_active", "response_already_completed", "context_length_exceeded", "model_not_found", "unsupported_parameter":
			code = candidate
		}
		errorType := "api_error"
		switch candidate := upstreamError.Get("type").String(); candidate {
		case "invalid_request_error", "server_error", "rate_limit_error", "authentication_error", "permission_error", "not_found_error", "overloaded_error":
			errorType = candidate
		}
		if !upstreamError.Exists() {
			// Responses SSE uses a flat error event, unlike WebSocket errors.
			if clean, err := sjson.SetBytes(data, prefix+"message", message); err == nil {
				data = clean
			}
			// Keep a standardized error code; never copy diagnostic fields.
			if candidate := gjson.GetBytes(data, prefix+"code").String(); candidate == "server_error" || candidate == "context_length_exceeded" || candidate == "invalid_request_error" {
				code = candidate
			}
			if clean, err := sjson.SetBytes(data, prefix+"code", code); err == nil {
				data = clean
			}
		} else {
			publicError := map[string]any{"code": code, "message": message}
			if upstreamError.Get("type").Exists() {
				publicError["type"] = errorType
			}
			if number := upstreamError.Get("code"); number.Type == gjson.Number && number.Int() >= 400 && number.Int() <= 599 && number.Float() == float64(number.Int()) {
				publicError["code"] = number.Int()
			}
			switch status := upstreamError.Get("status").String(); status {
			case "INVALID_ARGUMENT", "UNAUTHENTICATED", "PERMISSION_DENIED", "NOT_FOUND", "RESOURCE_EXHAUSTED", "INTERNAL", "UNAVAILABLE", "DEADLINE_EXCEEDED":
				publicError["status"] = status
			}
			if clean, err := sjson.DeleteBytes(data, prefix+"message"); err == nil {
				data = clean
			}
			errorJSON, err := Marshal(publicError)
			if err != nil {
				continue
			}
			if clean, err := sjson.SetRawBytes(data, path, errorJSON); err == nil {
				data = clean
			}
		}
		for _, field := range []string{"metadata", "debug", "details"} {
			if clean, err := sjson.DeleteBytes(data, prefix+field); err == nil {
				data = clean
			}
		}
	}
	return data
}

// PublicRelaySSE filters complete SSE frames, including multiline data events.
// Comments and event framing are kept; [DONE] is not interpreted as JSON.
//
// redactErrors selects the error policy for the payload: true replaces upstream
// failure text with the privacy template, false (relay error pass-through)
// removes gateway provenance and, with privacy set, hides what error messages
// say about the upstream and the gateway's account there.
func PublicRelaySSE(frame []byte, requestID string, redactErrors bool, privacy *UpstreamErrorPrivacy) []byte {
	newline := []byte("\n")
	if bytes.Contains(frame, []byte("\r\n")) {
		newline = []byte("\r\n")
	}
	lines := bytes.Split(frame, newline)
	var payload []byte
	errorEvent := false
	first := -1
	for i, line := range lines {
		if bytes.HasPrefix(line, []byte("event:")) && strings.Contains(strings.ToLower(string(line[6:])), "error") {
			errorEvent = true
		}
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		if first >= 0 {
			payload = append(payload, '\n')
		} else {
			first = i
		}
		payload = append(payload, bytes.TrimPrefix(line[5:], []byte(" "))...)
	}
	if first < 0 {
		return frame
	}
	input := payload
	if errorEvent && redactErrors {
		// The client needs a parseable error envelope to react to. Under
		// pass-through an unparsable frame is forwarded as the upstream wrote it.
		if !gjson.ValidBytes(input) {
			input = []byte(`{"type":"error"}`)
		} else if clean, err := sjson.SetBytes(input, "type", "error"); err == nil {
			input = clean
		}
	}
	clean := publicRelayJSON(input, requestID, redactErrors, redactErrors)
	if !redactErrors && privacy != nil && bytes.Contains(clean, []byte("error")) && gjson.ValidBytes(clean) {
		if !privacy.GatewayError {
			clean = HideUpstreamAccountErrors(clean, requestID)
		}
		clean = privacy.filterJSON(clean)
	}
	if bytes.Equal(clean, payload) {
		return frame
	}
	var out bytes.Buffer
	for i, line := range lines {
		if bytes.HasPrefix(line, []byte("data:")) {
			if i != first {
				continue
			}
			out.WriteString("data: ")
			// Sanitization can retain newlines from a multiline upstream JSON object.
			out.Write(bytes.ReplaceAll(clean, []byte("\n"), append(append([]byte{}, newline...), []byte("data: ")...)))
		} else {
			out.Write(line)
		}
		if i < len(lines)-1 {
			out.Write(newline)
		}
	}
	return out.Bytes()
}

const (
	KimiCacheWriteTokens5mHeader = "Msh-Usage-Cache-Write-Tokens-5m"
	KimiCacheWriteTokens1hHeader = "Msh-Usage-Cache-Write-Tokens-1h"
)

// RelayProtocolHeader is an allowlist, so new infrastructure fingerprint headers
// cannot accidentally become public. Gateway-owned CORS/security/request headers
// are applied separately; an upstream must not overwrite them.
func RelayProtocolHeader(name string, values []string) bool {
	switch http.CanonicalHeaderKey(name) {
	case KimiCacheWriteTokens5mHeader, KimiCacheWriteTokens1hHeader:
		if len(values) != 1 {
			return false
		}
		// A token count is public usage data. Reject duplicate values and anything
		// other than a canonical nonnegative int32 count.
		count, err := strconv.ParseUint(values[0], 10, 31)
		return err == nil && strconv.FormatUint(count, 10) == values[0]
	case "Content-Type", "Content-Disposition", "Content-Encoding", "Cache-Control", "Expires", "Last-Modified", "Etag", "Retry-After", "Content-Range", "Accept-Ranges", "X-Accel-Buffering", "X-Reasoning-Included", "X-Codex-Turn-State":
		return true
	}
	return false
}
