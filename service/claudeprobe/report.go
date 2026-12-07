package claudeprobe

import (
	"math"
	"slices"
	"time"
)

// Report is the overall verdict. The check results are sent as they finish.
type Report struct {
	Model      string        `json:"model"`
	Full       bool          `json:"full"`
	StartedAt  int64         `json:"started_at"`
	FinishedAt int64         `json:"finished_at"`
	Level      Level         `json:"level"`
	Score      int           `json:"score"`
	Coverage   int           `json:"coverage"`
	Deductions []Deduction   `json:"deductions"`
	Verdicts   Verdicts      `json:"verdicts"`
	Stats      Stats         `json:"stats"`
	Models     []ModelResult `json:"models,omitempty"`
}

type Level string

const (
	LevelGenuine      Level = "genuine"
	LevelDoubtful     Level = "doubtful"
	LevelRisky        Level = "risky"
	LevelInsufficient Level = "insufficient"
	LevelUnreachable  Level = "unreachable"
)

// Deduction is what one check cost the score, out of 100.
type Deduction struct {
	ID     string `json:"id"`
	Points int    `json:"points"`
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
		stats.Requests++
		if !x.answered {
			// A probe may expect its request to be refused.
			if x.Status == 0 || x.Status == 429 || x.Status >= 500 {
				stats.Failed++
			}
			continue
		}
		latencies = append(latencies, x.LatencyMs)
		stats.InputTokens += x.reply.Usage.prompt()
		stats.OutputTokens += x.reply.Usage.OutputTokens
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

func (r *run) report() *Report {
	report := &Report{
		Model: r.target.Model, Full: r.target.Full,
		StartedAt: r.startedAt.UnixMilli(), FinishedAt: time.Now().UnixMilli(),
		Deductions: []Deduction{}, Stats: r.stats(), Models: r.models,
		Verdicts: Verdicts{
			Injection:    r.worst("injection", "shell"),
			Signature:    r.signatureVerdict(),
			Intelligence: r.worst("iq", "context"),
		},
	}
	report.Verdicts.Authenticity = r.authenticityVerdict(report.Verdicts.Signature)

	applicable, conclusive, scoreCap := 0, 0, 100
	earned := 0.0
	failed := false
	for _, entry := range catalog {
		check := r.checks[entry.ID]
		if check.Status == StatusSkip {
			continue
		}
		applicable += check.Weight
		switch check.Status {
		case StatusPass:
			earned += float64(check.Weight)
		case StatusWarn:
			earned += 0.6 * float64(check.Weight)
		case StatusFail:
			failed = true
			if check.scoreCap > 0 {
				scoreCap = min(scoreCap, check.scoreCap)
			}
		default:
			continue
		}
		conclusive += check.Weight
	}
	if r.checks["connect"].Status == StatusFail {
		report.Level = LevelUnreachable
		return report
	}
	report.Coverage = int(math.Round(float64(conclusive) / float64(max(applicable, 1)) * 100))
	report.Score = min(scoreCap, int(math.Round(earned/float64(max(conclusive, 1))*100)))
	for _, entry := range catalog {
		check := r.checks[entry.ID]
		lost := 0.0
		switch check.Status {
		case StatusWarn:
			lost = 0.4
		case StatusFail:
			lost = 1
		default:
			continue
		}
		report.Deductions = append(report.Deductions, Deduction{ID: check.ID, Points: max(1, int(math.Round(lost*float64(check.Weight)/float64(conclusive)*100)))})
	}
	slices.SortStableFunc(report.Deductions, func(a, b Deduction) int { return b.Points - a.Points })

	switch {
	case scoreCap <= 45:
		report.Level = LevelRisky
	case report.Coverage < 50:
		report.Level = LevelInsufficient
	case report.Score < 60:
		report.Level = LevelRisky
	case report.Score >= 90 && report.Coverage >= 70 && !failed:
		report.Level = LevelGenuine
	default:
		report.Level = LevelDoubtful
	}
	return report
}

// worst is the most serious conclusive result among the checks.
func (r *run) worst(ids ...string) Status {
	for _, status := range []Status{StatusFail, StatusWarn, StatusPass} {
		if slices.ContainsFunc(ids, func(id string) bool { return r.checks[id].Status == status }) {
			return status
		}
	}
	return StatusUnknown
}

// signatureVerdict needs a verified signature to pass: a fresh one alone can
// still be made up.
func (r *run) signatureVerdict() Status {
	if worst := r.worst("sig_fresh", "sig_verify", "sig_binding"); worst == StatusFail || worst == StatusUnknown {
		return worst
	}
	if r.checks["sig_verify"].Status == StatusPass || r.checks["sig_binding"].Status == StatusPass {
		return StatusPass
	}
	return StatusWarn
}

// authenticityVerdict combines the proofs of a real Claude backend. Only a
// verified signature proves one; weaker signs can raise doubts about it.
func (r *run) authenticityVerdict(signature Status) Status {
	forged := r.checks["sig_fresh"].scoreCap+r.checks["sig_verify"].scoreCap+r.checks["sig_binding"].scoreCap > 0
	doubts := r.worst("connect", "origin", "tools", "shell")
	switch {
	case r.checks["connect"].Status == StatusFail:
		return StatusUnknown
	case forged:
		return StatusFail
	case signature == StatusPass && r.checks["connect"].Status == StatusPass:
		return StatusPass
	case signature == StatusUnknown && doubts == StatusPass:
		return StatusUnknown
	}
	return StatusWarn
}
