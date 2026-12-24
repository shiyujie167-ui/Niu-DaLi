package claude

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/reasoning"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"

	"github.com/gin-gonic/gin"
)

type Adaptor struct {
}

func (a *Adaptor) ConvertGeminiRequest(c *gin.Context, info *relaycommon.RelayInfo, request *dto.GeminiChatRequest) (any, error) {
	if request == nil {
		return nil, errors.New("request is nil")
	}
	result, err := service.ConvertRequest(c, info, types.RelayFormatClaude, request)
	if err != nil {
		return nil, err
	}
	return result.Value, nil
}

func (a *Adaptor) ConvertClaudeRequest(c *gin.Context, info *relaycommon.RelayInfo, request *dto.ClaudeRequest) (any, error) {
	if info.HasChannelMeta() {
		info.AutoClaudeBinding = false
	}
	// The client's own settings are checked, before the gateway clears or
	// overrides any. A model name with a reasoning modifier is not an official
	// one, and the modifier replaces the client's thinking.
	if original, ok := info.Request.(*dto.ClaudeRequest); ok && info.ReasoningConversion == nil {
		model := request.Model
		if !reasoning.IsKnownClaudeModel(model) {
			model = info.OriginModelName
		}
		headers := http.Header{}
		if c != nil && c.Request != nil {
			CommonClaudeHeadersOperation(c, &headers, info)
		}
		var betas []string
		for beta := range strings.SplitSeq(strings.Join(headers.Values("anthropic-beta"), ","), ",") {
			betas = append(betas, strings.TrimSpace(beta))
		}
		// Per-message effort without its beta header would be rejected here, before
		// the upstream could answer with the 400 that claude_request_repair fixes.
		// The aggregated channel replays signed history as the client sent it.
		if info.ChannelOtherSettings.ClaudeOfficialParams && info.ChannelOtherSettings.ClaudeRequestRepair &&
			info.GetChannelID() != aggregatedClaudeChannelID && reasoning.IsKnownClaudeModel(model) &&
			!slices.Contains(betas, messageEffortBeta) && promoteUnannouncedEffort(request) {
			// info.Request stays as the client sent it, for a retry on another channel.
			promoted := *original
			promoted.Messages = request.Messages
			original = &promoted
			logger.LogInfo(c, common.LogText("Claude request sets effort per message without the %s beta; sending it for the whole request", messageEffortBeta))
		}
		if message := officialParamRejection(model, original, betas); message != "" {
			if info.ChannelOtherSettings.ClaudeOfficialParams {
				return nil, invalidRequestError(message)
			}
			logger.LogInfo(c, common.LogText("Claude request sets what the official API rejects for %s: %s", model, message))
		}
	}
	if message := StrictCheckRejection(c, info); message != "" {
		return nil, invalidRequestError(message)
	}
	// The official API takes a max_tokens of 0 and returns no output.
	if request.MaxTokens != nil && *request.MaxTokens == 0 && !info.ChannelOtherSettings.ClaudeRequiredFields {
		request.MaxTokens = nil
	}
	// Providers of other models also use this adaptor, with id rules of their own.
	if strings.HasPrefix(request.Model, "claude-") {
		// System blocks and tool IDs are part of the signed prefix. Do not
		// silently normalize them when the caller asks for binding checks.
		boundReplay := info.AutoClaudeBinding && len(request.Messages) > 1
		if info.GetChannelID() != aggregatedClaudeChannelID || (!usesThinkingBinding(c, request) && !boundReplay) {
			repairClaudeSystem(c, request)
			repairClaudeToolUseIDs(request)
		}
		if info.ChannelOtherSettings.ClaudeCacheSession {
			addCacheSession(c, request, info)
		}
	}
	if err := relayconvert.ApplyClaudeThinkingModel(request, info); err != nil {
		return nil, err
	}
	// A model reasoning suffix replaces the client's thinking config, but
	// block_binding is a conversation control, not a reasoning setting. Keep
	// the client's value when the rendered mode is still adaptive.
	if original, ok := info.Request.(*dto.ClaudeRequest); ok && original.Thinking != nil &&
		request.Thinking != nil && request.Thinking.Type == "adaptive" && len(request.Thinking.BlockBinding) == 0 {
		request.Thinking.BlockBinding = original.Thinking.BlockBinding
	}
	if request.MaxTokens == nil {
		defaultMaxTokens := uint(model_setting.GetClaudeSettings().GetDefaultMaxTokens(request.Model))
		request.MaxTokens = &defaultMaxTokens
	}
	// ApplyClaudeThinkingModel no longer rewrites request.Model. Do not write
	// a still-suffixed name back over the entry-normalized UpstreamModelName
	// (AWS/Vertex look up getAwsModelID / claudeModelMap from that field).
	if info.UpstreamModelName == "" {
		info.UpstreamModelName = request.Model
	}
	return request, nil
}

func invalidRequestError(message string) error {
	return types.WithClaudeError(types.ClaudeError{Type: "invalid_request_error", Message: message}, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
}

// StrictCheckRejection runs the checks the channel turned on, on the request as
// the client sent it, and returns the message of the first that fails.
func StrictCheckRejection(c *gin.Context, info *relaycommon.RelayInfo) string {
	request, ok := info.Request.(*dto.ClaudeRequest)
	if !ok {
		return ""
	}
	settings := info.ChannelOtherSettings
	if settings.ClaudeClientVersionCheck {
		if message := clientVersionRejection(info.UpstreamModelName, c.Request.UserAgent()); message != "" {
			return message
		}
	}
	if settings.ClaudeSystemBinding {
		if message := systemBindingRejection(c, info, request); message != "" {
			return message
		}
	}
	// Non-HTTP converters, including the DeepSeek adaptor, also enter here.
	if settings.ClaudeSignatureCheck || (c != nil && common.GetContextKeyBool(c, constant.ContextKeyStrictClaude)) {
		return signatureRejection(c, info, request)
	}
	return ""
}

func (a *Adaptor) ConvertAudioRequest(c *gin.Context, info *relaycommon.RelayInfo, request dto.AudioRequest) (io.Reader, error) {
	//TODO implement me
	return nil, errors.New("not implemented")
}

func (a *Adaptor) ConvertImageRequest(c *gin.Context, info *relaycommon.RelayInfo, request dto.ImageRequest) (any, error) {
	//TODO implement me
	return nil, errors.New("not implemented")
}

func (a *Adaptor) Init(info *relaycommon.RelayInfo) {
}

func (a *Adaptor) GetRequestURL(info *relaycommon.RelayInfo) (string, error) {
	requestURL := fmt.Sprintf("%s/v1/messages", info.ChannelBaseUrl)
	if !shouldAppendClaudeBetaQuery(info) {
		return requestURL, nil
	}

	parsedURL, err := url.Parse(requestURL)
	if err != nil {
		return "", err
	}
	query := parsedURL.Query()
	query.Set("beta", "true")
	parsedURL.RawQuery = query.Encode()
	return parsedURL.String(), nil
}

func shouldAppendClaudeBetaQuery(info *relaycommon.RelayInfo) bool {
	if info == nil {
		return false
	}
	if info.IsClaudeBetaQuery {
		return true
	}
	if info.ChannelOtherSettings.ClaudeBetaQuery {
		return true
	}
	return false
}

func CommonClaudeHeadersOperation(c *gin.Context, req *http.Header, info *relaycommon.RelayInfo) {
	// common headers operation
	// A client may send several anthropic-beta lines; the API reads one
	// comma-separated list, so forward all of them.
	anthropicBeta := strings.Join(c.Request.Header.Values("anthropic-beta"), ",")
	if anthropicBeta != "" {
		req.Set("anthropic-beta", anthropicBeta)
	}
	if !common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) {
		model_setting.GetClaudeSettings().WriteHeaders(info.OriginModelName, req)
	}
}

func (a *Adaptor) SetupRequestHeader(c *gin.Context, req *http.Header, info *relaycommon.RelayInfo) error {
	channel.SetupApiRequestHeader(info, c, req)
	req.Set("x-api-key", info.ApiKey)
	anthropicVersion := c.Request.Header.Get("anthropic-version")
	if anthropicVersion == "" {
		anthropicVersion = "2023-06-01"
	}
	req.Set("anthropic-version", anthropicVersion)
	CommonClaudeHeadersOperation(c, req, info)
	if info.GetChannelID() == aggregatedClaudeChannelID && info.AutoClaudeBinding &&
		len(info.RequestPluginSteps) == 0 && len(info.RequestPluginHeaders) == 0 &&
		len(relaycommon.GetEffectiveHeaderOverride(info)) == 0 &&
		!bindingHeader(&http.Request{Header: *req}) {
		values := append(req.Values("anthropic-beta"), thinkingBindingBeta)
		req.Set("anthropic-beta", strings.Join(values, ","))
		common.SetContextKey(c, constant.ContextKeyClaudeBindingAction, "enable_beta")
	}
	return nil
}

func (a *Adaptor) ConvertOpenAIRequest(c *gin.Context, info *relaycommon.RelayInfo, request *dto.GeneralOpenAIRequest) (any, error) {
	if request == nil {
		return nil, errors.New("request is nil")
	}
	result, err := service.ConvertRequest(c, info, types.RelayFormatClaude, request)
	if err != nil {
		return nil, err
	}
	return result.Value, nil
}

func (a *Adaptor) ConvertRerankRequest(c *gin.Context, relayMode int, request dto.RerankRequest) (any, error) {
	return nil, nil
}

func (a *Adaptor) ConvertEmbeddingRequest(c *gin.Context, info *relaycommon.RelayInfo, request dto.EmbeddingRequest) (any, error) {
	//TODO implement me
	return nil, errors.New("not implemented")
}

func (a *Adaptor) ConvertOpenAIResponsesRequest(c *gin.Context, info *relaycommon.RelayInfo, request dto.OpenAIResponsesRequest) (any, error) {
	result, err := service.ConvertRequest(c, info, types.RelayFormatClaude, &request)
	if err != nil {
		return nil, err
	}
	claudeRequest, ok := result.Value.(*dto.ClaudeRequest)
	if !ok {
		return nil, fmt.Errorf("expected Anthropic Messages request, got %T", result.Value)
	}
	return claudeRequest, nil
}

// keepAliveBody is an upstream response whose client is kept waiting: reading
// it to its end, or closing it, ends the keep-alive.
type keepAliveBody struct {
	io.ReadCloser
	stop func()
}

func (b *keepAliveBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.stop()
	}
	return n, err
}

func (b *keepAliveBody) Close() error {
	b.stop()
	return b.ReadCloser.Close()
}

const (
	selectedReplyKey    constant.ContextKey = "claude_selected_reply"
	gatewaySafetySource                     = "gateway_safety"
	upstreamHTTPSource                      = "upstream_http"
)

// Bind the audit source to the actual selected reply. A header or message ID
// can come from an intermediary and is not evidence of a model's decision.
type selectedReply struct {
	response *http.Response
	source   string
}

func selectClaudeReply(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response, source string) *http.Response {
	if info.GetChannelID() != aggregatedClaudeChannelID || c == nil || resp == nil || resp.StatusCode != http.StatusOK {
		return resp
	}
	common.SetContextKey(c, selectedReplyKey, selectedReply{response: resp, source: source})
	if source == gatewaySafetySource {
		// This attempt did not contact a provider. Do not attribute an
		// earlier attempt's identifiers to the local reply.
		c.Set(common.UpstreamRequestIdKey, "")
		common.SetContextKey(c, constant.ContextKeyPublicAwsRequestId, "")
		common.SetContextKey(c, constant.ContextKeyUpstreamRequestOrigin, "")
	}
	return resp
}

func claudeReplySource(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) string {
	if info.GetChannelID() != aggregatedClaudeChannelID || c == nil {
		return ""
	}
	selected, ok := common.GetContextKeyType[selectedReply](c, selectedReplyKey)
	common.SetContextKey(c, selectedReplyKey, nil)
	if !ok || resp == nil || selected.response != resp {
		return "unknown"
	}
	return selected.source
}

func (a *Adaptor) DoRequest(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader) (response any, err error) {
	if !info.IsStream && info.ChannelOtherSettings.ClaudeJSONKeepAlive {
		stop := helper.StartJSONKeepAlive(c, info.StartTime)
		defer func() {
			if resp, ok := response.(*http.Response); ok {
				resp.Body = &keepAliveBody{ReadCloser: resp.Body, stop: stop}
			} else {
				stop()
			}
		}()
	}
	passThrough := model_setting.GetGlobalSettings().PassThroughRequestEnabled || info.ChannelSetting.PassThroughBodyEnabled
	if info.ChannelOtherSettings.ClaudeSafetyRefusal && !passThrough {
		if refusal, err := a.claudeSafetyRefusal(c, info, requestBody); err != nil {
			return nil, err
		} else if refusal != nil {
			return selectClaudeReply(c, info, refusal, gatewaySafetySource), nil
		}
	}
	repair := (info.ChannelOtherSettings.ClaudeRequestRepair || info.ChannelOtherSettings.ClaudeSignatureRepair ||
		info.ChannelOtherSettings.ClaudeForeignSignatureRepair) && !passThrough
	if info.ChannelOtherSettings.ClaudeForeignSignatureRepair && !passThrough {
		if requestBody, err = dropRejectedThinking(c, info, requestBody); err != nil {
			return nil, err
		}
	}
	var upload *uploadTrace
	if repair {
		upload = traceUpload(c)
		defer common.SetContextKey(c, constant.ContextKeyUpstreamTrace, (*httptrace.ClientTrace)(nil))
	}
	resp, err := channel.DoApiRequest(a, c, info, requestBody)
	if err != nil {
		return nil, err
	}
	if info.ChannelOtherSettings.ClaudeComputerFallback && !passThrough {
		if resp, err = a.fallBackToCustomComputerTool(c, info, requestBody, resp); err != nil {
			return nil, err
		}
	}
	if repair {
		if err = answerStreamedRejection(c, resp); err != nil {
			return nil, err
		}
		if resp, err = a.repairRejectedRequest(c, info, requestBody, resp, upload); err != nil {
			return nil, err
		}
	}
	logHiddenRejection(c, requestBody, resp)
	// Never reconstruct a different response format (and its usage) on a
	// fixed route. Do not consume a JSON error as if it were an SSE stream.
	if common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) && resp.StatusCode == http.StatusOK {
		mediaType, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
		expected := "application/json"
		if info.IsStream {
			expected = "text/event-stream"
		}
		if !strings.EqualFold(strings.TrimSpace(mediaType), expected) {
			_ = resp.Body.Close()
			return nil, errors.New("unexpected Claude upstream response format")
		}
	}
	// A channel param override can turn streaming on for a client that asked
	// for JSON.
	if !info.IsStream && resp.StatusCode == http.StatusOK && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		if err = bufferClaudeStream(resp); err != nil {
			return nil, err
		}
	}
	return selectClaudeReply(c, info, resp, upstreamHTTPSource), nil
}

func (a *Adaptor) DoResponse(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (usage any, err *types.NewAPIError) {
	info.FinalRequestRelayFormat = types.RelayFormatClaude
	if info.ChannelOtherSettings.ClaudeSystemBinding {
		bindSessionSystem(c, info)
	}
	if info.RelayFormat == types.RelayFormatOpenAIResponses && info.IsStream {
		return ClaudeResponsesStreamHandler(c, resp, info)
	}
	if info.IsStream {
		return ClaudeStreamHandler(c, resp, info)
	} else {
		return ClaudeHandler(c, resp, info)
	}
}

func (a *Adaptor) GetModelList() []string {
	return ModelList
}

func (a *Adaptor) GetChannelName() string {
	return ChannelName
}
