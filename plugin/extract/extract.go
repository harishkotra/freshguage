// Package extract splits an LLM answer into atomic, time-sensitive claims.
//
// Design rule: this runs in Bifrost's PostLLMHook, so it must be allocation-cheap and
// must never touch the network. Everything here is pure text analysis.
package extract

import (
	"crypto/sha1"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
)

type Category string

const (
	Pricing     Category = "pricing"
	APIVersion  Category = "api_version"
	Leadership  Category = "leadership"
	Regulation  Category = "regulation"
	Limits      Category = "limits"
	Unclassified Category = "unclassified"
)

type Claim struct {
	ID          string   `json:"id"`
	Text        string   `json:"text"`
	Start       int      `json:"start"`
	End         int      `json:"end"`
	Category    Category `json:"category"`
	Materiality float64  `json:"materiality"`
	Anchors     []string `json:"anchors"`
}

var (
	numberRe   = regexp.MustCompile(`\d[\d,]*(?:\.\d+)?`)
	versionRe  = regexp.MustCompile(`\bv?\d+\.\d+(?:\.\d+)?\b`)
	properRe   = regexp.MustCompile(`\b[A-Z][a-zA-Z0-9]{2,}(?:\s+[A-Z][a-zA-Z0-9]{2,})*`)

	pricingRe = regexp.MustCompile(`(?i)(\$|€|£|₹|\busd\b|\bper (?:month|seat|user|year|monthly)\b|/mo\b|\bprice|\bpricing|\bcost|\bplan\b|\bfree tier|\bcredit)`)
	apiRe     = regexp.MustCompile(`(?i)(\bversion|\bsdk\b|\bapi\b|\bdeprecat|\brelease|\bendpoint|\bbreaking change|\bchangelog|\bminor\b|\bmajor\b)`)
	leaderRe  = regexp.MustCompile(`(?i)(\bCEO\b|\bCTO\b|\bCFO\b|\bCOO\b|\bfounder|\bco-founder|\bacquired|\bacquisition|\bpresident|\bchairman|\bchairwoman|\bappointed|\bresigned|\bstepped down|\bboard\b)`)
	lawRe     = regexp.MustCompile(`(?i)(\bGDPR\b|\bAI Act\b|\bregulat|\bstatute|\blaw\b|\bcompliance|\bfine|\bpenalt|\bturnover|\bdirective|\bSEC\b|\bFTC\b|\bDMA\b|\bDSA\b|\blicense|\bmandat)`)
	limitsRe  = regexp.MustCompile(`(?i)(\brate limit|\bRPS\b|\bQPS\b|\bquota|\bthroughput|\btokens per|\brequests per|\bconcurren)`)
)

// Claims returns the claim-bearing sentences of an answer, in document order.
// Sentences that carry no time-sensitive anchor are dropped: the product is a freshness
// auditor, not a fact-checker, and scoring every sentence is how naive builds lose precision.
func Claims(answer string, max int) []Claim {
	if max <= 0 {
		max = 12
	}
	var out []Claim
	seen := map[string]bool{}
	for _, loc := range sentences(answer) {
		raw := answer[loc[0]:loc[1]]
		text := strings.TrimSpace(raw)
		if len(text) < 8 || !isClaim(text) {
			continue
		}
		id := idFor(text)
		if seen[id] {
			continue
		}
		seen[id] = true
		c := Claim{
			ID:          id,
			Text:        text,
			Start:       loc[0],
			End:         loc[1],
			Category:    classify(text),
			Materiality: materiality(text),
			Anchors:     anchors(text),
		}
		out = append(out, c)
		if len(out) >= max {
			break
		}
	}
	return out
}

// sentences splits text into spans without breaking inside decimals or version numbers.
// This is not cosmetic: "the API is on v2.3.1" is a single claim, and a naive [.!?] split
// turns it into "the API is on v2" — a claim that no source can ever verify.
func sentences(s string) [][2]int {
	var out [][2]int
	isDigit := func(b byte) bool { return b >= '0' && b <= '9' }
	start, i := 0, 0
	for i < len(s) {
		c := s[i]
		if c == '.' || c == '!' || c == '?' {
			next := i + 1
			decimal := c == '.' && i > 0 && isDigit(s[i-1]) && next < len(s) && isDigit(s[next])
			if !decimal {
				out = append(out, [2]int{start, next})
				for next < len(s) && (s[next] == ' ' || s[next] == '\n' || s[next] == '\r' || s[next] == '\t') {
					next++
				}
				start = next
				i = next
				continue
			}
		}
		i++
	}
	if start < len(s) && strings.TrimSpace(s[start:]) != "" {
		out = append(out, [2]int{start, len(s)})
	}
	return out
}

// Sentences exposes the decimal-aware splitter so every package agrees on what a sentence is.
// Disagreement here is how a version number becomes two "claims" that nothing can verify.
func Sentences(s string) []string {
	var out []string
	for _, span := range sentences(s) {
		if t := strings.TrimSpace(s[span[0]:span[1]]); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// isClaim keeps sentences that assert something checkable and time-bound.
func isClaim(s string) bool {
	if strings.HasSuffix(s, "?") {
		return false
	}
	lower := strings.ToLower(s)
	if strings.Contains(lower, "i think") || strings.Contains(lower, "you could") ||
		strings.Contains(lower, "for example") || strings.Contains(lower, "in general") {
		return false
	}
	return versionRe.MatchString(s) || numberRe.MatchString(s) ||
		leaderRe.MatchString(s) || lawRe.MatchString(s) ||
		pricingRe.MatchString(s) || limitsRe.MatchString(s)
}

// classify picks one category. Order matters: pricing words outrank "api" because a
// sentence about "per-seat API pricing" is a price claim first.
func classify(s string) Category {
	switch {
	case pricingRe.MatchString(s):
		return Pricing
	case limitsRe.MatchString(s):
		return Limits
	case lawRe.MatchString(s):
		return Regulation
	case leaderRe.MatchString(s):
		return Leadership
	case versionRe.MatchString(s) && apiRe.MatchString(s):
		return APIVersion
	case versionRe.MatchString(s):
		return APIVersion
	}
	return Unclassified
}

// materiality weights a claim's contribution to the answer-level staleness index.
func materiality(s string) float64 {
	if versionRe.MatchString(s) || numberRe.MatchString(s) {
		if pricingRe.MatchString(s) || limitsRe.MatchString(s) {
			return 1.0
		}
		return 0.9
	}
	if leaderRe.MatchString(s) || lawRe.MatchString(s) {
		return 0.8
	}
	if len(properRe.FindAllString(s, -1)) > 0 {
		return 0.6
	}
	return 0.3
}

// anchors are the tokens an evidence quote must contain to be allowed to vote.
func anchors(s string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	for _, m := range versionRe.FindAllString(s, -1) {
		add(normalizeNumber(m))
	}
	for _, m := range numberRe.FindAllString(s, -1) {
		add(normalizeNumber(m))
	}
	for _, m := range properRe.FindAllString(s, -1) {
		if strings.ContainsAny(m, " ") || len(m) > 3 {
			add(m)
		}
	}
	return out
}

func normalizeNumber(s string) string {
	s = strings.ReplaceAll(s, ",", "")
	s = strings.TrimPrefix(strings.ToLower(s), "v")
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		if f == float64(int64(f)) {
			return strconv.FormatInt(int64(f), 10)
		}
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return s
}

// AnchorsOf exposes the anchor set for callers that only have the claim text (the audit
// worker re-derives anchors instead of duplicating regexes across packages).
func AnchorsOf(s string) []string { return anchors(s) }

func idFor(text string) string {
	h := sha1.Sum([]byte(strings.ToLower(strings.TrimSpace(text))))
	return hex.EncodeToString(h[:])[:12]
}

// Text returns the answer text with no transformation. Kept so callers do not reach into
// regex internals when they need to re-derive spans.
func Text(answer string) string { return answer }
