package claude

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// bufferedContentBlock collects the deltas of one streamed content block.
type bufferedContentBlock struct {
	start     string
	text      strings.Builder
	thinking  strings.Builder
	signature strings.Builder
	input     strings.Builder
	summary   strings.Builder
	citations []string
}

func (b *bufferedContentBlock) addDelta(delta gjson.Result) {
	switch delta.Get("type").String() {
	case "text_delta":
		b.text.WriteString(delta.Get("text").String())
	case "thinking_delta":
		b.thinking.WriteString(delta.Get("thinking").String())
	case "signature_delta":
		b.signature.WriteString(delta.Get("signature").String())
	case "input_json_delta":
		b.input.WriteString(delta.Get("partial_json").String())
	case "compaction_delta":
		b.summary.WriteString(delta.Get("content").String())
	case "citations_delta":
		b.citations = append(b.citations, delta.Get("citation").Raw)
	}
}

func (b *bufferedContentBlock) json() (string, error) {
	block := b.start
	var err error
	for _, field := range []struct{ name, value string }{
		{"text", b.text.String()},
		{"thinking", b.thinking.String()},
		{"signature", b.signature.String()},
		{"content", b.summary.String()},
	} {
		if field.value == "" {
			continue
		}
		if block, err = sjson.Set(block, field.name, gjson.Get(block, field.name).String()+field.value); err != nil {
			return "", err
		}
	}
	// A reply cut off by max_tokens can end inside the tool input. The block
	// then keeps the empty input it started with.
	if input := b.input.String(); gjson.Valid(input) {
		if block, err = sjson.SetRaw(block, "input", input); err != nil {
			return "", err
		}
	}
	if len(b.citations) > 0 {
		return sjson.SetRaw(block, "citations", "["+strings.Join(b.citations, ",")+"]")
	}
	return block, nil
}

// mergeEventMembers copies the members of a message_delta object into message
// at prefix. A null never replaces a value message_start reported.
func mergeEventMembers(message, prefix string, members gjson.Result) (string, error) {
	var err error
	members.ForEach(func(key, value gjson.Result) bool {
		path := prefix + key.String()
		if path == "input_transformations" && value.IsArray() && value.Get("#").Int() == 0 &&
			gjson.Get(message, "input_transformations.#").Int() > 0 {
			return true
		}
		if value.Type != gjson.Null || !gjson.Get(message, path).Exists() {
			message, err = sjson.SetRaw(message, path, value.Raw)
		}
		return err == nil
	})
	return message, err
}

// bufferClaudeStream reads the event stream in resp to its end and replaces the
// body with the JSON a non-streaming call returns. Streaming upstream keeps the
// connection active: a proxy such as Cloudflare answers 524 when a
// non-streaming reply takes too long to generate.
func bufferClaudeStream(resp *http.Response) error {
	upstream := resp.Body
	defer func() { _ = upstream.Close() }()
	idleTimeout := time.Duration(constant.StreamingTimeout) * time.Second
	idle := time.AfterFunc(idleTimeout, func() { _ = upstream.Close() })
	defer idle.Stop()

	var message string
	var content []*bufferedContentBlock
	blocks := make(map[int64]*bufferedContentBlock)
	state := &ClaudeResponseInfo{Usage: &dto.Usage{}}
	scanner := helper.NewStreamScanner(upstream)
	for done := false; !done; {
		if !scanner.Scan() {
			return fmt.Errorf("upstream stream ended before message_stop: %w", errors.Join(scanner.Err(), io.ErrUnexpectedEOF))
		}
		idle.Reset(idleTimeout)
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		event := gjson.Parse(data)
		eventType := event.Get("type").String()
		if eventType != "message_start" && eventType != "error" && message == "" {
			continue
		}
		switch eventType {
		case "message_start", "message_delta":
			var response dto.ClaudeResponse
			err := common.UnmarshalJsonStr(data, &response)
			if err != nil {
				return err
			}
			FormatClaudeResponseInfo(&response, nil, state)
			if eventType == "message_start" {
				message = event.Get("message").Raw
			}
			// Keep real transformation reports even when the wrapper emits
			// them at event level. An empty list must not erase earlier entries.
			if changes := event.Get("input_transformations"); changes.IsArray() {
				prev := gjson.Get(message, "input_transformations")
				if !prev.Exists() || (prev.Get("#").Int() == 0 && changes.Get("#").Int() != 0) {
					if message, err = sjson.SetRaw(message, "input_transformations", changes.Raw); err != nil {
						return err
					}
				}
			}
			if eventType == "message_start" {
				continue
			}
			// Same usage the streaming path reports and bills. After a compaction
			// the start usage describes the summarized prompt, not the reply's.
			if !slices.ContainsFunc(content, func(block *bufferedContentBlock) bool { return block.summary.Len() > 0 }) {
				event = gjson.Parse(patchClaudeMessageDeltaUsageData(data, buildMessageDeltaPatchUsage(&response, state)))
			}
			if message, err = mergeEventMembers(message, "", event.Get("delta")); err != nil {
				return err
			}
			if message, err = mergeEventMembers(message, "usage.", event.Get("usage")); err != nil {
				return err
			}
			if contextManagement := event.Get("context_management"); contextManagement.Exists() {
				if message, err = sjson.SetRaw(message, "context_management", contextManagement.Raw); err != nil {
					return err
				}
			}
		case "content_block_start":
			block := &bufferedContentBlock{start: event.Get("content_block").Raw}
			blocks[event.Get("index").Int()] = block
			content = append(content, block)
		case "content_block_delta":
			block := blocks[event.Get("index").Int()]
			if block == nil {
				return fmt.Errorf("upstream stream sent a delta for unknown content block %d", event.Get("index").Int())
			}
			block.addDelta(event.Get("delta"))
		case "error":
			// The non-streaming handler turns this body into the client error.
			message, content, done = data, nil, true
		case "message_stop":
			done = true
		}
	}

	if len(content) > 0 {
		parts := make([]string, 0, len(content))
		for _, block := range content {
			part, err := block.json()
			if err != nil {
				return err
			}
			parts = append(parts, part)
		}
		var err error
		if message, err = sjson.SetRaw(message, "content", "["+strings.Join(parts, ",")+"]"); err != nil {
			return err
		}
	}
	resp.Body = io.NopCloser(strings.NewReader(message))
	resp.ContentLength = int64(len(message))
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Del("Content-Length")
	return nil
}
