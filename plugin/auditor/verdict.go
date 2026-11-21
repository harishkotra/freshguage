package auditor

import (
	"regexp"
	"strings"

	"github.com/harishkotra/freshgauge/extract"
	"github.com/harishkotra/freshgauge/tavily"
)

// Verdict is one adjudication against one source.
type Verdict struct {
	Stance int    `json:"stance"` // +1 supports, -1 contradicts, 0 silent
	Quote  string `json:"quote"`
	Why    string `json:"why"`
}

var (
	personRe  = regexp.MustCompile(`\b[A-Z][a-z]+\s+[A-Z][a-z]+\b`)
	appointRe = regexp.MustCompile(`(?i)\b(appointed|named|replacing|replaced|succeeds|succeeded|stepped down|steps down|resigned|hired|joins|joined)\b`)

	moneyRe = regexp.MustCompile(`(?i)(?:[$€£₹]\s?\d[\d,]*(?:\.\d+)?|\d[\d,]*(?:\.\d+)?\s?(?:usd|eur|gbp|inr)\b|\d[\d,]*(?:\.\d+)?\s?/(?:mo|month|user|seat|year))`)
	versRe  = regexp.MustCompile(`\bv?\d+\.\d+(?:\.\d+)?\b`)
	capsRe  = regexp.MustCompile(`\b[A-Z][a-zA-Z0-9]{2,}(?:\s+[A-Z][a-zA-Z0-9]{2,})*`)

	changeRe = regexp.MustCompile(`(?i)\b(deprecat|no longer|sunset|removed|retired|replaced|latest|current|as of|released)\b`)
	roleRe   = regexp.MustCompile(`(?i)\b(CEO|CTO|CFO|COO|founder|co-founder|president|chairman|chairwoman)\b`)
	legalRe  = regexp.MustCompile(`(?i)\b(fine|penalt|liability|turnover|threshold|effective|applies|article|section)\b`)
)

// stopNames are capitalised words that appear in claims but carry no identity.
var stopNames = map[string]bool{
	"The": true, "This": true, "That": true, "Their": true, "There": true,
	"Company": true, "Model": true, "API": true, "SDK": true, "Pricing": true,
	"Plan": true, "Tier": true, "Enterprise": true, "Free": true, "Pro": true,
	"CEO": true, "CTO": true, "CFO": true, "COO": true, "Founder": true,
	"January": true, "February": true, "March": true, "April": true, "May": true,
	"June": true, "July": true, "August": true, "September": true, "October": true,
	"November": true, "December": true, "USD": true, "APIv": true,
}

// Adjudicate is the deterministic core: it decides a claim from one source's text using the
// anchors the claim itself carries. It is cheap, explainable, and — unlike a model call —
// it cannot hallucinate a quote, because every quote is a verbatim span of the source.
//
// Model escalation exists for the cases this cannot settle (see model.go), but the default
// path is this one, which is why auditing an answer costs one Tavily call per claim and no
// completion tokens.
func Adjudicate(cat extract.Category, claimText string, res tavily.Result) Verdict {
	body := res.Content
	if strings.TrimSpace(body) == "" {
		body = res.RawContent
	}
	if strings.TrimSpace(body) == "" {
		return Verdict{}
	}

	// Candidates are judged per line first, then per sentence: Tavily returns markdown tables,
	// and sentence-splitting alone glues eight priced models into one unreadable "sentence".
	// Among competing candidates the one that names the claim's own subject wins, so a page
	// listing ten models cites the row about the model being claimed, not the first row.
	subject := subjectTokens(claimText)
	var support, contradict Verdict
	bestSupport, bestContradict := -1, -1
	for _, line := range strings.Split(body, "\n") {
		for _, s := range extract.Sentences(line) {
			s = strings.TrimSpace(s)
			if len(s) < 8 {
				continue
			}
			st, why := judgeSentence(cat, claimText, s)
			if st == 0 {
				continue
			}
			rank := subjectOverlap(subject, s)
			if st == 1 && rank > bestSupport {
				bestSupport = rank
				support = Verdict{Stance: 1, Quote: quote(s), Why: why}
			}
			if st == -1 && rank > bestContradict {
				bestContradict = rank
				contradict = Verdict{Stance: -1, Quote: quote(s), Why: why}
			}
		}
	}

	// Contradiction needs a quote that actually names the competing value; support can rest
	// on a plain restatement. When both exist we let the caller's score decide by carrying
	// the contradiction, because a page that says two things is not proof of the claim.
	if contradict.Stance != 0 {
		return contradict
	}
	return support
}

func judgeSentence(cat extract.Category, claim, sent string) (int, string) {
	switch cat {
	case extract.Pricing:
		// A pricing page lists many models and many price kinds (input, output, cache,
		// batch, seats). Comparing "any money on the page" against the claim marked a
		// CURRENT price stale because a batch rate elsewhere on the page differed.
		// Gate on subject, model version, and price kind before comparing numbers.
		if !sameSubject(claim, sent) {
			return 0, ""
		}
		kind := priceKind(claim)
		cm := taggedPrices(claim, kind)
		sm := taggedPrices(sent, kind)
		if len(cm) == 0 {
			cm = moneyRe.FindAllString(claim, -1)
		}
		if len(sm) == 0 {
			if kind != "generic" {
				return 0, "" // the span never states this kind of price: not evidence
			}
			sm = moneyRe.FindAllString(sent, -1)
		}
		if len(sm) == 0 {
			return 0, ""
		}
		if anyAmountOverlap(cm, sm) {
			return 1, "same_price"
		}
		if len(cm) > 0 {
			return -1, "different_price"
		}
	case extract.Limits:
		cn, sn := numbers(claim), numbers(sent)
		if len(sn) == 0 || !strings.Contains(strings.ToLower(sent), "limit") &&
			!strings.Contains(strings.ToLower(sent), "quota") &&
			!strings.Contains(strings.ToLower(sent), "per ") {
			return 0, ""
		}
		if anyOverlap(cn, sn) {
			return 1, "same_limit"
		}
		if len(cn) > 0 {
			return -1, "different_limit"
		}
	case extract.APIVersion:
		cv, sv := versRe.FindAllString(claim, -1), versRe.FindAllString(sent, -1)
		if len(sv) == 0 {
			return 0, ""
		}
		if anyOverlap(versRe.FindAllString(claim, -1), sv) {
			return 1, "version_present"
		}
		if len(cv) > 0 && changeRe.MatchString(sent) {
			return -1, "version_superseded"
		}
	case extract.Leadership:
		claimed := personRe.FindAllString(claim, -1)
		if len(claimed) == 0 {
			return 0, ""
		}
		low := strings.ToLower(sent)
		named := map[string]bool{}
		for _, p := range claimed {
			named[strings.ToLower(p)] = true
		}
		hasClaimed := false
		for _, p := range claimed {
			if strings.Contains(low, strings.ToLower(p)) {
				hasClaimed = true
			}
		}
		// "Priya Raman replaces Dana Whitfield as CEO" names the claim's person AND a new
		// one. That is a contradiction, not support — the appoint/replace verb is the tell.
		// The appointee is the fact, so resolve who is being installed before judging: a
		// claim naming the successor is supported, even though the sentence also names the
		// person they replaced. Judging on "any other name appears" inverted this and
		// marked the correct answer stale.
		if who := appointee(sent); who != "" {
			if named[who] {
				return 1, "person_appointed"
			}
			return -1, "different_person_in_role"
		}
		if hasClaimed {
			return 1, "person_named"
		}
	case extract.Regulation:
		cn, sn := numbers(claim), numbers(sent)
		if len(sn) == 0 || !legalRe.MatchString(sent) {
			return 0, ""
		}
		if anyOverlap(cn, sn) {
			return 1, "same_legal_value"
		}
		if len(cn) > 0 {
			return -1, "different_legal_value"
		}
	default:
		if tokenOverlap(claim, sent) >= 0.6 {
			return 1, "restated"
		}
	}
	return 0, ""
}

var (
	versionTokenRe = regexp.MustCompile(`\d+(?:\.\d+)*`)
	moneyTokenRe   = regexp.MustCompile(`\$\s?[\d][\d,]*(?:\.\d+)?`)
	priceTagRes    = map[string][]*regexp.Regexp{
		"input": {
			regexp.MustCompile(`(?i)\$\s?([\d][\d,]*(?:\.\d+)?)\s*(?:/|per)?\s*(?:million|mtok|m\b|1m)?\s*(?:input|prompt)`),
			regexp.MustCompile(`(?i)(?:input|prompt)[^$\n]{0,28}\$\s?([\d][\d,]*(?:\.\d+)?)`),
		},
		"output": {
			regexp.MustCompile(`(?i)\$\s?([\d][\d,]*(?:\.\d+)?)\s*(?:/|per)?\s*(?:million|mtok|m\b|1m)?\s*(?:output|completion)`),
			regexp.MustCompile(`(?i)(?:output|completion)[^$\n]{0,28}\$\s?([\d][\d,]*(?:\.\d+)?)`),
		},
		"seat": {
			regexp.MustCompile(`(?i)\$\s?([\d][\d,]*(?:\.\d+)?)\s*(?:/|per)\s*(?:user|seat|month|member)`),
			regexp.MustCompile(`(?i)(?:per user|per seat|per month)[^$\n]{0,20}\$\s?([\d][\d,]*(?:\.\d+)?)`),
		},
	}
	priceStop = map[string]bool{
		"the": true, "and": true, "for": true, "per": true, "with": true, "costs": true,
		"cost": true, "million": true, "tokens": true, "token": true, "input": true,
		"output": true, "user": true, "users": true, "month": true, "monthly": true,
		"pricing": true, "price": true, "priced": true, "plan": true, "plans": true,
		"api": true, "currently": true, "now": true, "still": true, "has": true, "have": true,
	}
)

// priceKind names what a price is for, so an input rate is never compared to a batch rate.
func priceKind(s string) string {
	low := strings.ToLower(s)
	switch {
	case strings.Contains(low, "cache"), strings.Contains(low, "batch"):
		return "other"
	case strings.Contains(low, "input"), strings.Contains(low, "prompt"):
		return "input"
	case strings.Contains(low, "output"), strings.Contains(low, "completion"):
		return "output"
	case strings.Contains(low, "per user"), strings.Contains(low, "per seat"),
		strings.Contains(low, "per month"), strings.Contains(low, "/month"):
		return "seat"
	}
	return "generic"
}

// taggedPrices returns only the amounts explicitly labelled with the requested price kind.
func taggedPrices(s, kind string) []string {
	res, ok := priceTagRes[kind]
	if !ok {
		return nil
	}
	var out []string
	for _, re := range res {
		for _, m := range re.FindAllStringSubmatch(s, -1) {
			out = append(out, "$"+m[1])
		}
	}
	return out
}

// sameSubject requires the span to name the thing the claim names, including its version:
// "Claude Sonnet 5" must not be judged against a row about "Claude Fable 5.2".
func sameSubject(claim, span string) bool {
	lowSpan := strings.ToLower(span)
	var names []string
	for _, w := range strings.Fields(strings.ToLower(claim)) {
		w = strings.Trim(w, ".,;:()\"'$%")
		if len(w) < 3 || priceStop[w] || versionTokenRe.MatchString(w) {
			continue
		}
		names = append(names, w)
	}
	if len(names) > 0 {
		hit := false
		for _, n := range names {
			if strings.Contains(lowSpan, n) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	claimVers := versionTokens(claim)
	if len(claimVers) == 0 {
		return true
	}
	spanVers := map[string]bool{}
	for v, ok := range versionTokens(span) {
		if ok {
			spanVers[v] = true
		}
	}
	for v, ok := range claimVers {
		if ok && !spanVers[v] {
			return false
		}
	}
	return true
}

// versionTokens are the numeric identifiers in a text with prices removed, so "$2" is not
// mistaken for a model version while "5" and "5.5" stay distinct.
func versionTokens(s string) map[string]bool {
	out := map[string]bool{}
	for _, v := range versionTokenRe.FindAllString(moneyTokenRe.ReplaceAllString(s, ""), -1) {
		out[v] = true
	}
	return out
}

// subjectTokens are the content words of a claim, used to rank competing evidence spans.
func subjectTokens(claim string) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range strings.Fields(strings.ToLower(claim)) {
		w = strings.Trim(w, ".,;:()\"'$%")
		if len(w) < 3 || seen[w] || stopNames[strings.Title(w)] {
			continue
		}
		if regexp.MustCompile(`^\d`).MatchString(w) {
			continue
		}
		switch w {
		case "the", "and", "for", "per", "with", "that", "this", "costs", "cost", "million",
			"tokens", "token", "input", "output", "user", "users", "month", "monthly", "has",
			"have", "are", "was", "were", "can", "will", "its", "under", "from", "still":
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

func subjectOverlap(subject []string, span string) int {
	low := strings.ToLower(span)
	n := 0
	for _, t := range subject {
		if strings.Contains(low, t) {
			n++
		}
	}
	return n
}

func quote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		s = s[:400] + "…"
	}
	return s
}

func numbers(s string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`\d[\d,]*(?:\.\d+)?`).FindAllString(s, -1) {
		out = append(out, strings.ReplaceAll(m, ",", ""))
	}
	return out
}

func amountValue(s string) string { return strings.Join(numbers(s), "") }

func anyAmountOverlap(claim, source []string) bool {
	cs := map[string]bool{}
	for _, c := range claim {
		cs[amountValue(c)] = true
	}
	for _, s := range source {
		if cs[amountValue(s)] {
			return true
		}
	}
	return false
}

func anyOverlap(a, b []string) bool {
	set := map[string]bool{}
	for _, x := range a {
		set[strings.ToLower(strings.TrimPrefix(x, "v"))] = true
	}
	for _, y := range b {
		if set[strings.ToLower(strings.TrimPrefix(y, "v"))] {
			return true
		}
	}
	return false
}

func namesIn(s string) []string {
	var out []string
	for _, m := range capsRe.FindAllString(s, -1) {
		if stopNames[m] || len(m) < 4 {
			continue
		}
		out = append(out, m)
	}
	return out
}

func tokenOverlap(a, b string) float64 {
	ta := tokens(a)
	if len(ta) == 0 {
		return 0
	}
	tb := tokens(b)
	set := map[string]bool{}
	for _, t := range tb {
		set[t] = true
	}
	hit := 0
	for _, t := range ta {
		if set[t] {
			hit++
		}
	}
	return float64(hit) / float64(len(ta))
}

func tokens(s string) []string {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '.' && r != '$'
	})
	var out []string
	for _, f := range fields {
		if len(f) > 2 {
			out = append(out, f)
		}
	}
	return out
}

// appointee returns the person a sentence installs into a role, lowercased, or "" when the
// sentence does not describe an appointment. "Acme appointed Priya Raman as CEO, replacing
// Dana Whitfield" yields "priya raman": the predecessor is context, not the fact.
func appointee(sent string) string {
	low := strings.ToLower(sent)
	for _, marker := range []string{"appointed ", "named ", "promoted ", "hired "} {
		if i := strings.Index(low, marker); i >= 0 {
			if p := personRe.FindString(sent[i+len(marker):]); p != "" {
				return strings.ToLower(p)
			}
		}
	}
	// "<Name> as CEO" and "<Name> replaces …" put the name before the role word.
	for _, idx := range personRe.FindAllStringIndex(sent, -1) {
		tail := strings.TrimSpace(strings.ToLower(sent[idx[1]:]))
		if strings.HasPrefix(tail, "as ") || strings.HasPrefix(tail, "replaces ") ||
			strings.HasPrefix(tail, "is the new") || strings.HasPrefix(tail, "becomes ") {
			return strings.ToLower(sent[idx[0]:idx[1]])
		}
	}
	return ""
}
