package claudeprobe

import (
	"regexp"
	"strconv"
	"strings"
)

// traits are the model features the probes depend on.
type traits struct {
	family  string
	version int // 4.6 is 46; 0 when the name is not a recognized Claude model
}

var (
	modelPattern       = regexp.MustCompile(`(opus|sonnet|haiku|fable|mythos)-(\d{1,2})(?:[-.](\d{1,2}))?(?:$|\D)`)
	legacyModelPattern = regexp.MustCompile(`claude-(\d)(?:[-.](\d))?-(opus|sonnet|haiku)`)
)

func traitsOf(model string) traits {
	model = strings.ToLower(model)
	family, major, minor := "", "", ""
	if match := modelPattern.FindStringSubmatch(model); match != nil {
		family, major, minor = match[1], match[2], match[3]
	} else if match := legacyModelPattern.FindStringSubmatch(model); match != nil {
		major, minor, family = match[1], match[2], match[3]
	} else {
		return traits{}
	}
	majorNumber, _ := strconv.Atoi(major)
	minorNumber, _ := strconv.Atoi(minor)
	return traits{family: family, version: majorNumber*10 + minorNumber}
}

func (t traits) supportsThinking() bool {
	return t.version == 0 || t.version >= 37
}

// thinking is the request field that turns reasoning on. Models from 4.6 on
// choose their own budget; unrecognized names are assumed to be recent.
func (t traits) thinking() map[string]any {
	if t.version == 0 || t.version >= 46 {
		return map[string]any{"type": "adaptive"}
	}
	return map[string]any{"type": "enabled", "budget_tokens": 2048}
}

// bindsThinking reports whether the model ties a thinking block to the
// conversation, model and organization that produced it.
func (t traits) bindsThinking() bool {
	switch t.family {
	case "fable", "mythos":
		return t.version >= 51
	case "opus", "sonnet", "haiku":
		return t.version >= 55
	}
	return false
}

// cacheableWords is a prompt length safely above the model's cache minimum.
func (t traits) cacheableWords() int {
	if t.version >= 48 || (t.family == "sonnet" && t.version >= 40) {
		return 2600
	}
	return 6000
}
