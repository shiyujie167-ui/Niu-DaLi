package claude

import (
	"bufio"
	"bytes"
	"cmp"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/service"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	// toolNameRejection is the part that Claude's messages on a tool name share:
	// the name has a character it does not allow, is empty, or is too long.
	toolNameRejection = ".name: String should "
	maxToolNameLength = 128
)

// upstreamToolNames maps each tool name in the request that Claude does not
// accept to the name sent for it. The same tools get the same names in every
// turn of a conversation.
func upstreamToolNames(body []byte) map[string]string {
	var rejected []string
	taken := make(map[string]bool)
	add := func(name gjson.Result) {
		if name.Type != gjson.String {
			return
		}
		if name.Str == "" || len(name.Str) > maxToolNameLength || invalidToolUseIDChars.MatchString(name.Str) {
			rejected = append(rejected, name.Str)
		} else {
			taken[name.Str] = true
		}
	}
	for _, tool := range gjson.GetBytes(body, "tools").Array() {
		add(tool.Get("name"))
	}
	add(gjson.GetBytes(body, "tool_choice.name"))
	for _, message := range gjson.GetBytes(body, "messages").Array() {
		for _, block := range contentBlocks(message) {
			if block.Get("type").String() == "tool_use" {
				add(block.Get("name"))
			}
		}
	}

	names := make(map[string]string, len(rejected))
	for _, name := range rejected {
		if _, named := names[name]; named {
			continue
		}
		base := cmp.Or(invalidToolUseIDChars.ReplaceAllString(name, "_"), "_")
		upstreamName := base[:min(len(base), maxToolNameLength)]
		for n := 2; taken[upstreamName]; n++ {
			suffix := fmt.Sprintf("_%d", n)
			upstreamName = base[:min(len(base), maxToolNameLength-len(suffix))] + suffix
		}
		taken[upstreamName] = true
		names[name] = upstreamName
	}
	return names
}

// renameTools gives the tools Claude rejects by name one it accepts, wherever
// the request names them. restoreToolNames undoes it in the response.
func renameTools(body []byte, _ string) ([]byte, error) {
	names := upstreamToolNames(body)
	if len(names) == 0 {
		return body, nil
	}
	rename := func(raw, field string) (string, error) {
		name := gjson.Get(raw, field)
		upstreamName, renamed := names[name.String()]
		if !name.Exists() || !renamed {
			return raw, nil
		}
		return sjson.Set(raw, field, upstreamName)
	}

	renamed, err := rename(string(body), "tool_choice.name")
	if err != nil {
		return nil, err
	}
	for i := range gjson.Get(renamed, "tools").Array() {
		if renamed, err = rename(renamed, fmt.Sprintf("tools.%d.name", i)); err != nil {
			return nil, err
		}
	}
	return editContentBlocks([]byte(renamed), func(_ string, block gjson.Result) (string, error) {
		switch block.Get("type").String() {
		case "tool_use":
			return rename(block.Raw, "name")
		case "tool_result":
			raw := block.Raw
			content := block.Get("content")
			if !content.IsArray() {
				return raw, nil
			}
			for i, item := range content.Array() {
				if item.Get("type").String() != "tool_reference" {
					continue
				}
				var err error
				if raw, err = rename(raw, fmt.Sprintf("content.%d.tool_name", i)); err != nil {
					return "", err
				}
			}
			return raw, nil
		}
		return block.Raw, nil
	})
}

// restoreToolNames makes the tool calls in resp use the client's names again.
// names is what upstreamToolNames returned for the request resp answers.
func restoreToolNames(resp *http.Response, names map[string]string) error {
	if len(names) == 0 || resp.StatusCode != http.StatusOK {
		return nil
	}
	clientNames := make(map[string]string, len(names))
	for name, upstreamName := range names {
		clientNames[upstreamName] = name
	}
	upstream := resp.Body
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		resp.Body = &toolNameStream{Closer: upstream, upstream: bufio.NewReader(upstream), clientNames: clientNames}
		return nil
	}

	body, err := io.ReadAll(upstream)
	service.CloseResponseBodyGracefully(resp)
	if err != nil {
		return err
	}
	for i, block := range gjson.GetBytes(body, "content").Array() {
		name, renamed := clientNames[block.Get("name").String()]
		if !renamed || block.Get("type").String() != "tool_use" {
			continue
		}
		if body, err = sjson.SetBytes(body, fmt.Sprintf("content.%d.name", i), name); err != nil {
			return err
		}
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Del("Content-Length")
	return nil
}

// toolNameStream is an event stream whose tool calls use the client's names.
type toolNameStream struct {
	io.Closer
	upstream    *bufio.Reader
	clientNames map[string]string
	line        []byte
	err         error
}

func (s *toolNameStream) Read(p []byte) (int, error) {
	if len(s.line) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		s.line, s.err = s.upstream.ReadBytes('\n')
		s.restore()
		if len(s.line) == 0 {
			return 0, s.err
		}
	}
	n := copy(p, s.line)
	s.line = s.line[n:]
	return n, nil
}

// restore puts the client's name into the line when it starts a tool call.
func (s *toolNameStream) restore() {
	data, ok := bytes.CutPrefix(s.line, []byte("data:"))
	if !ok || !bytes.Contains(data, []byte("content_block_start")) {
		return
	}
	event := gjson.ParseBytes(data)
	name, renamed := s.clientNames[event.Get("content_block.name").String()]
	if !renamed || event.Get("type").String() != "content_block_start" || event.Get("content_block.type").String() != "tool_use" {
		return
	}
	if restored, err := sjson.SetBytes(data, "content_block.name", name); err == nil {
		s.line = append([]byte("data:"), restored...)
	}
}
