package claude

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const computerToolType = "computer_20251124"

// foreignThinkingRejection is in the 400 for a thinking block of another
// conversation. The tools are part of a conversation, so one that began with
// the custom computer tool has to keep it.
const foreignThinkingRejection = "bound to a different conversation"

// customComputerToolDescription takes the width and the height of the screen.
const customComputerToolDescription = `Control a computer with its mouse and keyboard, and see its screen. The screen is %d x %d pixels, and coordinates are [x, y] in pixels from its top left corner. Take a screenshot before acting, and again to check what an action did.
- screenshot: see the screen.
- left_click, right_click, middle_click, double_click, triple_click: click at coordinate. Text can name a modifier key to hold, such as shift.
- mouse_move: move the pointer to coordinate.
- left_click_drag: drag from start_coordinate to coordinate.
- left_mouse_down, left_mouse_up: press or release the left button where the pointer is.
- scroll: scroll at coordinate in scroll_direction by scroll_amount clicks of the wheel.
- type: type text.
- key: press the key or key combination in text, such as Return or ctrl+s.
- hold_key: hold the key in text for duration seconds.
- wait: wait for duration seconds.`

const customComputerToolZoom = `
- zoom: see region, given as [x0, y0, x1, y1], at full resolution.`

const customComputerToolSchema = `{"type":"object","properties":{` +
	`"action":{"type":"string","enum":["screenshot","left_click","right_click","middle_click","double_click","triple_click","mouse_move","left_click_drag","left_mouse_down","left_mouse_up","scroll","type","key","hold_key","wait"]},` +
	`"coordinate":{"type":"array","items":{"type":"integer"},"minItems":2,"maxItems":2},` +
	`"start_coordinate":{"type":"array","items":{"type":"integer"},"minItems":2,"maxItems":2},` +
	`"text":{"type":"string"},` +
	`"scroll_direction":{"type":"string","enum":["up","down","left","right"]},` +
	`"scroll_amount":{"type":"integer"},` +
	`"duration":{"type":"number"}},"required":["action"]}`

const customComputerToolRegion = `{"type":"array","items":{"type":"integer"},"minItems":4,"maxItems":4}`

// withCustomComputerTool returns the request body with Claude's own computer
// use tool turned into a custom tool that is called the same way, or nil when
// the request does not have that tool.
func withCustomComputerTool(body []byte) ([]byte, error) {
	tools := gjson.GetBytes(body, "tools").Array()
	index := slices.IndexFunc(tools, func(tool gjson.Result) bool { return tool.Get("type").String() == computerToolType })
	if index < 0 {
		return nil, nil
	}
	native := tools[index]
	description := fmt.Sprintf(customComputerToolDescription, native.Get("display_width_px").Int(), native.Get("display_height_px").Int())
	schema := customComputerToolSchema
	var err error
	if native.Get("enable_zoom").Bool() {
		description += customComputerToolZoom
		if schema, err = sjson.Set(schema, "properties.action.enum.-1", "zoom"); err != nil {
			return nil, err
		}
		if schema, err = sjson.SetRaw(schema, "properties.region", customComputerToolRegion); err != nil {
			return nil, err
		}
	}
	// The other fields, such as cache_control, are common to all tools.
	custom := native.Raw
	for _, field := range []string{"type", "display_width_px", "display_height_px", "display_number", "enable_zoom"} {
		if custom, err = sjson.Delete(custom, field); err != nil {
			return nil, err
		}
	}
	if custom, err = sjson.Set(custom, "description", description); err != nil {
		return nil, err
	}
	if custom, err = sjson.SetRaw(custom, "input_schema", schema); err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(body, fmt.Sprintf("tools.%d", index), []byte(custom))
}

// fallBackToCustomComputerTool sends a request whose computer use tool the
// upstream cannot serve again with a custom tool in its place. It returns that
// response when it is a success, and resp otherwise.
func (a *Adaptor) fallBackToCustomComputerTool(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader, resp *http.Response) (*http.Response, error) {
	replayable, ok := requestBody.(common.ReplayableBody)
	if !ok || (resp.StatusCode != http.StatusServiceUnavailable && resp.StatusCode != http.StatusBadRequest) {
		return resp, nil
	}
	rejection, err := io.ReadAll(resp.Body)
	service.CloseResponseBodyGracefully(resp)
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(rejection))
	if resp.StatusCode == http.StatusBadRequest && !strings.Contains(gjson.GetBytes(rejection, "error.message").String(), foreignThinkingRejection) {
		return resp, nil
	}

	reader, err := replayable.NewReader()
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		return nil, err
	}
	// Replacing a tool changes the prefix of every signed block.
	if info.GetChannelID() == aggregatedClaudeChannelID && protectsThinkingPrefix(c, resp, body) {
		return resp, nil
	}
	body, err = withCustomComputerTool(body)
	if err != nil || body == nil {
		return resp, nil
	}

	requestID := c.GetString(common.UpstreamRequestIdKey)
	awsRequestID := common.GetContextKeyString(c, constant.ContextKeyPublicAwsRequestId)
	retried, err := channel.DoApiRequest(a, c, info, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	logger.LogInfo(c, common.LogText("Claude computer use tool replaced and sent again: status %d", retried.StatusCode))
	if retried.StatusCode == http.StatusOK {
		return retried, nil
	}
	service.CloseResponseBodyGracefully(retried)
	// The client gets resp, so the log and the headers name its request.
	c.Set(common.UpstreamRequestIdKey, requestID)
	common.SetContextKey(c, constant.ContextKeyPublicAwsRequestId, awsRequestID)
	return resp, nil
}
