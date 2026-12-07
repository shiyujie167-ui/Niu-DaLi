package claudeprobe

import (
	"context"
	"encoding/xml"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// IQItem is the result of one reasoning question.
type IQItem struct {
	Dimension string `json:"dimension"` // web console message keys
	Name      string `json:"name"`
	Expected  string `json:"expected"`
	Stated    string `json:"stated"`
	Correct   bool   `json:"correct"`
	Answered  bool   `json:"answered"`
}

func (r *run) checkIQ(ctx context.Context, check *Check) {
	items := make([]IQItem, len(r.questions))
	var wg sync.WaitGroup
	for i, question := range r.questions {
		wg.Go(func() {
			x, _ := r.reason(ctx, check, request{label: question.name, body: map[string]any{
				"max_tokens": 16000, "stream": true, "messages": []any{userMessage(question.prompt)},
			}})
			stated, correct := question.grade(x.reply.text())
			items[i] = IQItem{
				Dimension: question.dimension, Name: question.name, Expected: question.answer, Stated: stated, Correct: correct,
				Answered: x.answered && x.reply.StopReason != "max_tokens",
			}
		})
	}
	wg.Wait()
	answered, correct := 0, 0
	missed := map[string]int{}
	for _, item := range items {
		status := StatusUnknown
		if item.Answered {
			answered++
			status = StatusPass
			if item.Correct {
				correct++
			} else {
				status = StatusFail
				missed[item.Dimension]++
			}
		}
		check.Items = append(check.Items, Item{Name: item.Name, Status: status, Expected: item.Expected, Actual: item.Stated})
	}
	check.metric("items", items)
	check.metric("correct", correct)
	check.metric("answered", answered)

	// The small models are allowed twice as many misses as the large ones.
	allowance := 1
	if r.traits.family == "haiku" || (r.traits.version > 0 && r.traits.version < 45) {
		allowance = 2
	}
	wrong := answered - correct
	blank := false // a dimension where nothing was right
	for _, misses := range missed {
		blank = blank || misses >= questionsPerDimension
	}
	params := map[string]any{"correct": correct, "total": answered}
	switch {
	case answered*2 <= len(items):
		check.conclude(StatusUnknown, "Too few questions were answered")
	case wrong <= allowance && !blank:
		check.conclude(StatusPass, "Full strength: {{correct}} of {{total}} questions right", params)
	case wrong <= allowance*3:
		check.conclude(StatusWarn, "Slightly weak: {{correct}} of {{total}} questions right", params)
	default:
		check.conclude(StatusFail, "Clearly weakened: {{correct}} of {{total}} questions right", params)
		check.scoreCap = redLine
	}
}

// Pelican is one model's drawing of a pelican riding a bicycle.
type Pelican struct {
	Model string `json:"model"`
	SVG   string `json:"svg,omitempty"`
	Score int    `json:"score"`
	Error string `json:"error,omitempty"`
}

const (
	pelicanPrompt   = "Generate an SVG of a pelican riding a bicycle. Reply with the SVG code only."
	maxPelicanBytes = 60 << 10
	// sampledPelicans is how many models draw when not all of them do.
	sampledPelicans = 3
)

var (
	svgPattern = regexp.MustCompile(`(?s)<svg[\s>].*</svg>`)
	svgShapes  = []string{"path", "circle", "ellipse", "rect", "line", "polyline", "polygon"}
)

func (r *run) checkPelican(ctx context.Context, check *Check) {
	models := []string{r.target.Model}
	if r.target.Options.AllModels {
		others := slices.DeleteFunc(slices.Clone(r.target.Models), func(name string) bool { return name == r.target.Model })
		if !r.target.Options.EveryPelican {
			slices.SortStableFunc(others, func(a, b string) int { return traitsOf(b).rank() - traitsOf(a).rank() })
			// One of each family tells more than three versions of one.
			seen := map[string]bool{r.traits.family: true}
			others = slices.DeleteFunc(others, func(name string) bool {
				family := traitsOf(name).family
				repeated := seen[family]
				seen[family] = true
				return repeated
			})
			others = others[:min(len(others), sampledPelicans-1)]
		}
		models = append(models, others[:min(len(others), maxCheckedModels-1)]...)
	}
	pelicans := make([]Pelican, len(models))
	var wg sync.WaitGroup
	for i, model := range models {
		wg.Go(func() {
			x := r.ask(ctx, check, request{label: model, body: map[string]any{
				"model": model, "max_tokens": 16000, "stream": true, "messages": []any{userMessage(pelicanPrompt)},
			}})
			pelicans[i] = Pelican{Model: model, Error: x.Error}
			if svg := svgPattern.FindString(x.reply.text()); len(svg) <= maxPelicanBytes {
				pelicans[i].SVG, pelicans[i].Score = r.target.Mask(svg), gradePelican(svg)
			}
		})
	}
	wg.Wait()
	check.metric("pelicans", pelicans)
	if own := pelicans[0]; own.SVG == "" && own.Error != "" {
		check.conclude(StatusUnknown, "Request failed: {{error}}", map[string]any{"error": own.Error})
		return
	}
	for _, pelican := range pelicans {
		status := StatusUnknown
		if pelican.Error == "" || pelican.SVG != "" {
			status = StatusFail
			if pelican.Score >= 70 {
				status = StatusPass
			} else if pelican.Score >= 45 {
				status = StatusWarn
			}
		}
		check.Items = append(check.Items, Item{Name: pelican.Model, Status: status, Expected: "≥ 70", Actual: strconv.Itoa(pelican.Score)})
	}
	params := map[string]any{"score": pelicans[0].Score}
	switch check.Items[0].Status {
	case StatusPass:
		check.conclude(StatusPass, "A detailed drawing, {{score}} of 100", params)
	case StatusWarn:
		check.conclude(StatusWarn, "A crude drawing, {{score}} of 100", params)
	default:
		check.conclude(StatusFail, "Not a usable drawing, {{score}} of 100", params)
	}
}

// gradePelican scores how a drawing is built, from 0 to 100: whether it is
// valid, how many shapes, curves and colors it uses, and whether it has wheels.
func gradePelican(svg string) int {
	type wheel struct{ x, y, radius float64 }
	var wheels []wheel
	shapes, curves := 0, 0
	colors := map[string]bool{}
	sized := false
	decoder := xml.NewDecoder(strings.NewReader(svg))
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0
		}
		element, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		attributes := map[string]string{}
		for _, attribute := range element.Attr {
			attributes[attribute.Name.Local] = attribute.Value
			if name := attribute.Name.Local; (name == "fill" || name == "stroke" || name == "stop-color") && attribute.Value != "none" {
				colors[strings.ToLower(attribute.Value)] = true
			}
		}
		name := element.Name.Local
		sized = sized || (name == "svg" && (attributes["viewBox"] != "" || attributes["width"] != ""))
		if slices.Contains(svgShapes, name) {
			shapes++
		}
		if name == "path" || name == "ellipse" || name == "polygon" {
			curves++
		}
		if name == "circle" {
			x, _ := strconv.ParseFloat(attributes["cx"], 64)
			y, _ := strconv.ParseFloat(attributes["cy"], 64)
			radius, _ := strconv.ParseFloat(attributes["r"], 64)
			wheels = append(wheels, wheel{x, y, radius})
		}
	}

	if shapes == 0 {
		return 0
	}
	score := 20 + 25*min(shapes, 15)/15 + 10*min(curves, 5)/5 + 15*min(len(colors), 5)/5
	if sized {
		score += 5
	}
	// Two circles of one size, side by side and apart, are the wheels. Circles
	// placed by a transform have no useful position, so equal sizes count too.
	best := 0
	for i, a := range wheels {
		for _, b := range wheels[:i] {
			if a.radius < 10 || math.Abs(a.radius-b.radius) > 0.2*a.radius {
				continue
			}
			best = max(best, 15)
			if math.Abs(a.y-b.y) <= 0.3*a.radius && math.Abs(a.x-b.x) >= 1.5*a.radius {
				best = 25
			}
		}
	}
	return score + best
}

// checkPerf summarizes the timing of every request. It costs no requests.
func (r *run) checkPerf(_ context.Context, check *Check) {
	stats := r.stats()
	params := map[string]any{"ttft": stats.AvgTTFTMs, "tps": stats.TokensPerSecond, "throttled": stats.Throttled}
	switch {
	case stats.streamed < 3:
		check.conclude(StatusUnknown, "Too few streamed requests to judge speed")
	case stats.AvgTTFTMs > 10000:
		check.conclude(StatusFail, "Very slow: first token after {{ttft}} ms on average", params)
	case stats.AvgTTFTMs > 4000:
		check.conclude(StatusWarn, "Slow: first token after {{ttft}} ms on average", params)
	case stats.Throttled > 0:
		check.conclude(StatusWarn, "The upstream limited {{throttled}} requests", params)
	default:
		check.conclude(StatusPass, "First token after {{ttft}} ms, {{tps}} tokens per second", params)
	}
}
