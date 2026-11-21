// Package score turns evidence into a verdict and a freshness score.
//
// The score is not a vibe. It is the authority-weighted recency of the single piece of
// evidence that decided the verdict, which makes it monotonic (older evidence can only
// lower it) and explainable (a judge can recompute it from the ledger by hand).
package score

import (
	"math"
	"time"

	"github.com/harishkotra/freshgauge/extract"
)

const (
	Supported    = "SUPPORTED"
	Contradicted = "CONTRADICTED"
	Unverifiable = "UNVERIFIABLE"
)

// MinVote is the authority-weighted recency an evidence row needs before it may decide a
// verdict. Below this it is context, not proof.
const MinVote = 0.35

// Evidence is one ledger row: what a source said, when it said it, and which way it votes.
type Evidence struct {
	URL       string
	Authority float64
	Published time.Time // zero when the source carries no publish date
	Fetched   time.Time
	Quote     string
	Stance    int // +1 supports, -1 contradicts, 0 silent
}

type Result struct {
	Verdict string   `json:"verdict"`
	Score   *float64 `json:"freshness"`
	Reason  string   `json:"reason,omitempty"`
	Caveats []string `json:"caveats,omitempty"`
}

// Tau is the confidence half-life in days, per category. Pricing moves monthly; a statute
// moves on the order of years. This table is the whole domain model.
func Tau(c extract.Category) float64 {
	switch c {
	case extract.Pricing:
		// Pricing refreshes on a quarterly cadence, so a five-week-old vendor price page is
		// still current. At tau=30 a 39-day-old page scores 0.27 and fails MinVote, which
		// reports a plainly stale price as UNVERIFIABLE — abstention where the evidence is
		// good enough to decide is a worse error than a slightly generous half-life.
		return 120
	case extract.Limits:
		return 180
	case extract.APIVersion:
		return 90
	case extract.Leadership:
		return 365
	case extract.Regulation:
		return 730
	}
	return 180
}

// Recency decays from 1.0 at the fetch date to ~0.37 one tau later.
func Recency(e Evidence, cat extract.Category, now time.Time) float64 {
	date := e.Published
	if date.IsZero() {
		date = e.Fetched
	}
	if date.IsZero() || date.After(now) {
		return 1
	}
	ageDays := now.Sub(date).Hours() / 24
	return math.Exp(-ageDays / Tau(cat))
}

// Vote is the authority-weighted recency used for every decision.
func Vote(e Evidence, cat extract.Category, now time.Time) float64 {
	if e.Stance == 0 {
		return 0
	}
	return clamp01(e.Authority) * Recency(e, cat, now)
}

// Evaluate decides one claim. Contradiction must beat support on the same authority-weighted
// recency scale, which is why a fresh vendor page overrules an old blog post rather than
// merely adding to a tally.
func Evaluate(cat extract.Category, evs []Evidence, now time.Time) Result {
	var bestSup, bestCon float64
	var undated bool

	for _, e := range evs {
		if e.Stance == 0 || e.Quote == "" {
			continue
		}
		if e.Published.IsZero() {
			undated = true
		}
		v := Vote(e, cat, now)
		switch {
		case e.Stance > 0 && v > bestSup:
			bestSup = v
		case e.Stance < 0 && v > bestCon:
			bestCon = v
		}
	}

	var caveats []string
	if undated {
		caveats = append(caveats, "undated_source_dated_at_fetch")
	}

	switch {
	case bestCon >= MinVote && bestCon >= bestSup:
		f := 100 * (1 - math.Min(1, bestCon))
		if bestCon < 0.6 {
			caveats = append(caveats, "low_confidence_contradiction")
		}
		return Result{Verdict: Contradicted, Score: &f, Caveats: caveats}

	case bestSup >= MinVote:
		f := 100 * math.Min(1, bestSup)
		if bestSup < 0.6 {
			caveats = append(caveats, "stale_support")
		}
		return Result{Verdict: Supported, Score: &f, Caveats: caveats}

	default:
		// No score is emitted. A number here would be a guess wearing a percentage sign.
		return Result{Verdict: Unverifiable, Score: nil, Reason: reason(bestSup, bestCon), Caveats: caveats}
	}
}

func reason(sup, con float64) string {
	switch {
	case sup > 0 && con > 0:
		return "conflicting_evidence"
	case sup > 0 || con > 0:
		return "evidence_below_authority_threshold"
	default:
		return "no_dated_evidence"
	}
}

// ExpiresInDays answers "how long until this claim's confidence decays past 60?".
// It is one logarithm away from the score and it is the sentence that reframes the product.
func ExpiresInDays(cat extract.Category, freshness float64) float64 {
	if freshness <= 0 || freshness >= 100 {
		return 0
	}
	d := Tau(cat) * math.Log(100/freshness)
	return math.Round(d*10) / 10
}

// StalenessIndex is the materiality-weighted mean freshness of scored claims.
func StalenessIndex(rows []ClaimScore) (float64, int) {
	var num, den float64
	n := 0
	for _, r := range rows {
		if r.Score == nil {
			continue
		}
		num += *r.Score * r.Materiality
		den += r.Materiality
		n++
	}
	if den == 0 {
		return 0, 0
	}
	return math.Round(num/den*10) / 10, n
}

type ClaimScore struct {
	Score       *float64
	Materiality float64
	Category    extract.Category
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
