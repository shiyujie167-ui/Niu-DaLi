package claude

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var claudeCodeUserAgent = regexp.MustCompile(`^claude-cli/(\d+)\.(\d+)\.(\d+)`)

// minClaudeCodeVersions holds the oldest Claude Code release that supports a model.
var minClaudeCodeVersions = map[string][3]int{
	"claude-opus-5-5": {2, 1, 280},
}

// clientVersionRejection returns the message for a Claude Code release that is
// too old for model, and "" for every other client.
func clientVersionRejection(model, userAgent string) string {
	minimum, ok := minClaudeCodeVersions[model]
	if !ok {
		return ""
	}
	version := claudeCodeUserAgent.FindStringSubmatch(userAgent)
	if version == nil {
		return ""
	}
	for i, least := range minimum {
		part, err := strconv.Atoi(version[i+1])
		if err != nil || part > least {
			return ""
		}
		if part < least {
			return fmt.Sprintf("[claude_client_version_unsupported] at headers.User-Agent: Claude Code %s does not support %s. Upgrade to %d.%d.%d or later.",
				strings.Join(version[1:], "."), model, minimum[0], minimum[1], minimum[2])
		}
	}
	return ""
}
