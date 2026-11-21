package auditor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/harishkotra/freshgauge/extract"
	"github.com/harishkotra/freshgauge/score"
	"github.com/harishkotra/freshgauge/store"
	"github.com/harishkotra/freshgauge/tavily"
)

// modelAdjudicate is the escalation path for claims the lexical judge cannot settle —
// paraphrases, unit changes, "starting at" pricing. It only runs when a model is configured,
// and it is bounded: one call per unresolved claim, on the cheapest configured model.
//
// The returned quote is validated against the source text. A model that invents a quote gets
// its verdict discarded, because an unverifiable citation is worse than no verdict.
func (a *Auditor) modelAdjudicate(ctx context.Context, cat extract.Category, claim string, res tavily.Result) (Verdict, error) {
	body := res.Content
	if body == "" {
		body = res.RawContent
	}
	if strings.TrimSpace(body) == "" {
		return Verdict{}, fmt.Errorf("empty source")
	}

	sys := `You compare one claim against one web source. Reply with JSON only:
{"stance": 1|0|-1, "quote": "<verbatim span from the source>", "why": "<8 words max>"}
stance 1 = the source states the same fact; -1 = the source states a conflicting fact; 0 = the source does not address it.
The quote MUST be copied character-for-character from the source. Never paraphrase the quote.`

	user := fmt.Sprintf("CLAIM KIND: %s\nCLAIM: %s\n\nSOURCE (%s):\n%s", cat, claim, res.URL, truncate(body, 6000))

	out, err := a.complete(ctx, a.cfg.AdjudicatorModel, sys, user, true)
	if err != nil {
		return Verdict{}, err
	}

	var parsed struct {
		Stance int    `json:"stance"`
		Quote  string `json:"quote"`
		Why    string `json:"why"`
	}
	if err := json.Unmarshal([]byte(stripJSONFence(out)), &parsed); err != nil {
		return Verdict{}, err
	}
	if parsed.Stance > 1 {
		parsed.Stance = 1
	}
	if parsed.Stance < -1 {
		parsed.Stance = -1
	}
	if parsed.Stance != 0 && !strings.Contains(normalizeSpace(body), normalizeSpace(parsed.Quote)) {
		return Verdict{}, fmt.Errorf("quote not found in source")
	}
	return Verdict{Stance: parsed.Stance, Quote: quote(parsed.Quote), Why: "model:" + parsed.Why}, nil
}

// complete is the single gateway call helper. It goes through Bifrost, not to a provider
// directly, so the audit's own model traffic is also routed, metered, and cached by the
// gateway it is auditing for.
func (a *Auditor) complete(ctx context.Context, model, system, user string, jsonMode bool) (string, error) {
	if a.cfg.GatewayURL == "" || model == "" {
		return "", fmt.Errorf("no model configured")
	}
	reqBody := map[string]any{
		"model":       model,
		"temperature": 0,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
	}
	if jsonMode {
		reqBody["response_format"] = map[string]string{"type": "json_object"}
	}
	payload, _ := json.Marshal(reqBody)

	url := strings.TrimRight(a.cfg.GatewayURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if a.cfg.GatewayKey != "" {
		req.Header.Set("Authorization", "Bearer "+a.cfg.GatewayKey)
	}

	client := &http.Client{Timeout: 45 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}
	if parsed.Error != nil {
		return "", fmt.Errorf("gateway: %s", parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return "", fmt.Errorf("gateway: empty choices")
	}
	return parsed.Choices[0].Message.Content, nil
}

// Reanswer regenerates only the claims that failed verification, keeping the rest of the
// answer byte-identical. This is the difference between "your answer is 40% stale" and
// "here is your answer, corrected" — the second one is a product.
func (a *Auditor) Reanswer(ctx context.Context, aud *store.Audit, model string) (string, error) {
	var stale []string
	var evidence []string
	for _, c := range aud.Claims {
		if c.Verdict != score.Contradicted {
			continue
		}
		stale = append(stale, "- "+c.Text)
		for _, e := range c.Evidence {
			if e.Stance < 0 && e.Quote != "" {
				evidence = append(evidence, fmt.Sprintf("  [%s] %q (published %s)", e.URL, e.Quote, dateOf(e)))
			}
		}
	}
	if len(stale) == 0 {
		return "", fmt.Errorf("no contradicted claims in this audit")
	}

	sys := "You repair stale statements. Output only the rewritten sentences, one per line, prefixed with '- '. Never add new facts beyond the supplied evidence."
	user := "STALE CLAIMS:\n" + strings.Join(stale, "\n") +
		"\n\nLIVE EVIDENCE:\n" + strings.Join(evidence, "\n") +
		"\n\nRewrite each stale claim so it matches the live evidence."

	return a.complete(ctx, model, sys, user, false)
}

func dateOf(e store.EvidenceRow) string {
	if e.Published != nil {
		return e.Published.Format("2006-01-02")
	}
	return "undated, fetched " + e.Fetched.Format("2006-01-02")
}

func stripJSONFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if i := strings.Index(s, "\n"); i >= 0 {
			s = s[i+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	return strings.TrimSpace(s)
}

func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

var _ = extract.AnchorsOf // anchors are available to callers that need them without re-regex
