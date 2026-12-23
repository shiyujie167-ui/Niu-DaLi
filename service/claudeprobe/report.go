package claudeprobe

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// Report is the overall verdict. The check results are sent as they finish.
type Report struct {
	Model      string        `json:"model"`
	Options    Options       `json:"options"`
	StartedAt  int64         `json:"started_at"`
	FinishedAt int64         `json:"finished_at"`
	Level      Level         `json:"level"`
	Score      int           `json:"score"`
	Coverage   int           `json:"coverage"`
	Deductions []Deduction   `json:"deductions"`
	Domains    []DomainScore `json:"domains,omitempty"`
	Verdicts   Verdicts      `json:"verdicts"`
	Stats      Stats         `json:"stats"`
	Models     []ModelResult `json:"models,omitempty"`
}

type Level string

const (
	LevelGenuine      Level = "genuine"
	LevelStrong       Level = "strong" // nothing wrong, with authenticity not tested
	LevelDoubtful     Level = "doubtful"
	LevelRisky        Level = "risky"
	LevelInsufficient Level = "insufficient"
	LevelUnreachable  Level = "unreachable"
)

// Deduction is what one check cost the score, out of 100. The deductions of a
// run add up to 100 less its score.
type Deduction struct {
	ID     string `json:"id"`
	Points int    `json:"points"`
}

// DomainScore is how the checks of one domain did, out of 100. A red line
// limits the score of the run, not that of each domain.
type DomainScore struct {
	ID       string `json:"id"`
	Score    int    `json:"score"`
	Coverage int    `json:"coverage"` // share of the weight of its checks that gave an answer
}

type Verdicts struct {
	Injection    Status `json:"injection"`
	Signature    Status `json:"signature"`
	Authenticity Status `json:"authenticity"`
	Intelligence Status `json:"intelligence"`
}

type Stats struct {
	Requests        int   `json:"requests"`
	Failed          int   `json:"failed"`
	Throttled       int   `json:"throttled"`
	InputTokens     int   `json:"input_tokens"`
	OutputTokens    int   `json:"output_tokens"`
	AvgTTFTMs       int64 `json:"avg_ttft_ms"`
	P95LatencyMs    int64 `json:"p95_latency_ms"`
	TokensPerSecond int   `json:"tokens_per_second"`

	streamed int
}

func (r *run) stats() Stats {
	stats := Stats{Throttled: r.throttled}
	var latencies []int64
	var ttft, generationMs int64
	generated := 0
	for _, x := range r.exchanges {
		if x.official {
			continue
		}
		stats.Requests++
		stats.InputTokens += x.reply.Usage.prompt()
		stats.OutputTokens += x.reply.Usage.OutputTokens
		if !x.answered {
			// A probe may expect its request to be refused.
			if x.Status == 0 || x.Status == 429 || x.Status >= 500 {
				stats.Failed++
			}
			continue
		}
		latencies = append(latencies, x.LatencyMs)
		if x.TTFTMs > 0 {
			stats.streamed++
			ttft += x.TTFTMs
			if x.reply.Usage.OutputTokens >= 30 && x.LatencyMs > x.TTFTMs {
				generated += x.reply.Usage.OutputTokens
				generationMs += x.LatencyMs - x.TTFTMs
			}
		}
	}
	if len(latencies) > 0 {
		slices.Sort(latencies)
		stats.P95LatencyMs = latencies[int(math.Ceil(float64(len(latencies))*0.95))-1]
	}
	if stats.streamed > 0 {
		stats.AvgTTFTMs = ttft / int64(stats.streamed)
	}
	if generationMs > 0 {
		stats.TokensPerSecond = int(int64(generated) * 1000 / generationMs)
	}
	return stats
}

const (
	// Every condition of a genuine channel.
	genuineScore    = 92
	genuineCoverage = 80
	// redLine is the most a run can score with a result that no honest relay
	// gives. It alone makes a channel risky, however well the rest went.
	redLine = 55
)

func (r *run) report() *Report {
	report := &Report{
		Model: r.target.Model, Options: r.target.Options,
		StartedAt: r.startedAt.UnixMilli(), FinishedAt: time.Now().UnixMilli(),
		Deductions: []Deduction{}, Stats: r.stats(), Models: r.models,
		Verdicts: Verdicts{
			Injection:    r.worst("injection", "shell"),
			Signature:    r.signatureVerdict(),
			Intelligence: r.worst("iq", "context"),
		},
	}
	report.Verdicts.Authenticity = r.authenticityVerdict(report.Verdicts.Signature)
	if r.unreachable {
		report.Level = LevelUnreachable
		return report
	}

	applicable, conclusive, scoreCap, capping := 0, 0, 100, ""
	lost := map[string]float64{}
	totalLost := 0.0
	failed := false
	var domains []string
	domainWeights := map[string]*struct{ applicable, conclusive int }{}
	domainLost := map[string]float64{}
	for _, id := range r.plan {
		check := r.checks[id]
		if check.Status == StatusSkip {
			continue
		}
		weights := domainWeights[check.Domain]
		if weights == nil {
			weights = &struct{ applicable, conclusive int }{}
			domainWeights[check.Domain] = weights
			domains = append(domains, check.Domain)
		}
		applicable += check.Weight
		weights.applicable += check.Weight
		switch check.Status {
		case StatusPass:
		case StatusWarn:
			lost[id] = 0.5 * float64(check.Weight)
		case StatusFail:
			lost[id] = float64(check.Weight)
			failed = true
		default:
			continue
		}
		if check.scoreCap > 0 && check.scoreCap < scoreCap {
			scoreCap, capping = check.scoreCap, id
		}
		totalLost += lost[id]
		conclusive += check.Weight
		weights.conclusive += check.Weight
		domainLost[check.Domain] += lost[id]
	}
	share := 100 / float64(max(conclusive, 1))
	report.Coverage = int(math.Round(float64(conclusive) / float64(max(applicable, 1)) * 100))
	earned := int(math.Round((float64(conclusive) - totalLost) * share))
	report.Score = min(scoreCap, earned)

	// Whole points by the largest remainder, so that they add up to what the
	// checks cost. The check that capped the score is charged with the rest.
	owed := 100 - earned
	type remainder struct {
		id    string
		share float64
	}
	var remainders []remainder
	points := map[string]int{}
	for _, id := range r.plan {
		if lost[id] > 0 {
			exact := lost[id] * share
			points[id] = int(exact)
			owed -= points[id]
			remainders = append(remainders, remainder{id, exact - float64(points[id])})
		}
	}
	slices.SortStableFunc(remainders, func(a, b remainder) int { return cmp.Compare(b.share, a.share) })
	for i := 0; owed > 0 && i < len(remainders); i++ {
		points[remainders[i].id]++
		owed--
	}
	points[capping] += earned - report.Score
	for _, id := range r.plan {
		if points[id] > 0 {
			report.Deductions = append(report.Deductions, Deduction{ID: id, Points: points[id]})
		}
	}
	slices.SortStableFunc(report.Deductions, func(a, b Deduction) int { return b.Points - a.Points })
	for _, domain := range domains {
		weights := domainWeights[domain]
		score := DomainScore{ID: domain, Coverage: int(math.Round(float64(weights.conclusive) / float64(max(weights.applicable, 1)) * 100))}
		if weights.conclusive > 0 {
			score.Score = int(math.Round((float64(weights.conclusive) - domainLost[domain]) / float64(weights.conclusive) * 100))
		}
		report.Domains = append(report.Domains, score)
	}

	signature := report.Verdicts.Signature
	switch {
	case scoreCap <= redLine:
		report.Level = LevelRisky
	case report.Coverage < 50:
		report.Level = LevelInsufficient
	case report.Score < 60:
		report.Level = LevelRisky
	case failed || report.Score < genuineScore || report.Coverage < genuineCoverage:
		report.Level = LevelDoubtful
	case signature == StatusSkip:
		report.Level = LevelStrong
	case signature == StatusPass:
		report.Level = LevelGenuine
	default:
		report.Level = LevelDoubtful
	}
	return report
}

// worst is the most serious conclusive result among the checks, or a skip when
// none of them belongs to this run.
func (r *run) worst(ids ...string) Status {
	found := map[Status]bool{}
	for _, id := range ids {
		if check := r.checks[id]; check != nil && check.Status != StatusSkip {
			status := check.Status
			if check.relayed && status == StatusWarn {
				status = StatusPass
			}
			found[status] = true
		}
	}
	if len(found) == 0 {
		return StatusSkip
	}
	for _, status := range []Status{StatusFail, StatusWarn, StatusPass} {
		if found[status] {
			return status
		}
	}
	return StatusUnknown
}

// signatureVerdict needs signatures that are both fresh and verified: a fresh
// one alone can still be made up.
func (r *run) signatureVerdict() Status {
	worst := r.worst("sig_fresh", "sig_verify", "sig_binding", "sig_official")
	if worst == StatusPass && r.worst("sig_verify") != StatusPass && r.worst("sig_official") != StatusPass {
		worst = StatusWarn
	}
	// Fields and times can be copied from genuine signatures, so they raise doubts
	// but settle none.
	if doubt := r.worst("sig_fields", "sig_time"); doubt == StatusFail || doubt == StatusWarn && worst != StatusFail {
		return doubt
	}
	return worst
}

// authenticityVerdict combines the proofs of a real Claude backend. Only a
// verified signature proves one; weaker signs can raise doubts about it.
func (r *run) authenticityVerdict(signature Status) Status {
	forged := slices.ContainsFunc([]string{"connect", "origin", "identity", "sig_fresh", "sig_verify", "sig_binding", "sig_fields", "sig_time", "sig_official"}, func(id string) bool {
		return r.checks[id] != nil && r.checks[id].Status == StatusFail && r.checks[id].scoreCap > 0 && r.checks[id].scoreCap <= 70
	})
	doubts := r.worst("connect", "origin", "identity", "tools", "shell")
	switch {
	case r.unreachable:
		return StatusUnknown
	case forged:
		return StatusFail
	case signature == StatusSkip:
		return StatusSkip
	case signature == StatusPass && doubts != StatusFail:
		return StatusPass
	case signature == StatusUnknown && doubts == StatusPass:
		return StatusUnknown
	}
	return StatusWarn
}
