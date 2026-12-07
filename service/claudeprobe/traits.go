package claudeprobe

import (
	"regexp"
	"slices"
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

// rank orders models by how much a relay gains from weakening them. Opus comes
// first, being the expensive model most channels sell.
func (t traits) rank() int {
	return slices.Index([]string{"", "haiku", "mythos", "fable", "sonnet", "opus"}, t.family)*1000 + t.version
}

func (t traits) supportsThinking() bool {
	return t.version == 0 || t.version >= 37
}

// reasoningStyle is how a request turns thinking on.
type reasoningStyle struct {
	thinking map[string]any
	effort   string
}

func (s reasoningStyle) apply(body map[string]any) {
	if s.thinking != nil {
		body["thinking"] = s.thinking
	}
	if s.effort != "" {
		body["output_config"] = map[string]any{"effort": s.effort}
	}
}

// reasoningStyles are the ways to turn thinking on, the model's own one first.
// Models from 4.6 on choose their own budget; unrecognized names are assumed to
// be recent. The later styles are for upstreams that do not know the first.
func (t traits) reasoningStyles(effort string) []reasoningStyle {
	if !t.supportsThinking() {
		return []reasoningStyle{{}}
	}
	budget := map[string]int{"low": 2048, "high": 8192, "xhigh": 10000, "max": 12000}[effort]
	if budget == 0 {
		budget = 4096
	}
	adaptive := reasoningStyle{thinking: map[string]any{"type": "adaptive"}}
	fixed := reasoningStyle{thinking: map[string]any{"type": "enabled", "budget_tokens": budget}}
	if t.version > 0 && t.version < 46 {
		return []reasoningStyle{fixed, adaptive, {}}
	}
	if effort == "" {
		return []reasoningStyle{adaptive, fixed, {}}
	}
	return []reasoningStyle{{thinking: adaptive.thinking, effort: effort}, adaptive, fixed, {}}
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

// weakerModel is a model that has to drop this model's thinking. A model reads
// the thinking of weaker ones too, so one that reads it exposes an impostor.
func (t traits) weakerModel() string {
	if !t.bindsThinking() || t.version > 55 {
		return ""
	}
	return map[string]string{"fable": "claude-opus-5-5", "opus": "claude-sonnet-5-5", "sonnet": "claude-haiku-5-5"}[t.family]
}

// fixedSampling reports whether the model refuses sampling parameters and
// thinking budgets.
func (t traits) fixedSampling() bool {
	switch t.family {
	case "opus":
		return t.version >= 47
	case "sonnet":
		return t.version >= 50
	case "haiku":
		return t.version >= 55
	}
	return t.version > 0
}

// tokenizer is what the model's tokenizer makes of two probes, as measured on
// the Anthropic API: the prompt "Hi", and each further word of " apple apple".
// Both are 0 for a model that was not measured.
func (t traits) tokenizer() (greeting, perWord int) {
	switch {
	case t.version < 45 || t.version > 55:
		return 0, 0
	case !t.fixedSampling():
		return 8, 1
	case t.version == 47:
		return 14, 2
	case t.version <= 50:
		return 9, 2
	}
	return 11, 2
}

// cacheableWords is a prompt length safely above the model's cache minimum.
func (t traits) cacheableWords() int {
	switch {
	case t.version >= 55 || (t.family != "sonnet" && t.family != "haiku" && t.version >= 50):
		return 900
	case t.version >= 48 || (t.family == "sonnet" && t.version >= 40):
		return 2000
	case t.version == 47:
		return 3200
	}
	return 6000
}
