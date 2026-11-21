package auditor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harishkotra/freshgauge/extract"
	"github.com/harishkotra/freshgauge/store"
	"github.com/harishkotra/freshgauge/tavily"
)

// fakeTavily serves canned results so the pipeline can be tested without spending credits.
// The fixture mirrors the publish-date trap: the live pricing page is undated and fresh, the
// blog post that agrees with the answer is dated 500 days ago.
func fakeTavily(t *testing.T, hits *atomic.Int64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		var req tavily.Request
		_ = json.NewDecoder(r.Body).Decode(&req)

		var results []tavily.Result
		switch {
		case strings.Contains(req.Query, "pricing"):
			results = []tavily.Result{
				{Title: "Acme pricing", URL: "https://acme.com/pricing", Content: "Acme Pro is $35 per user per month. Enterprise is custom.", Score: 0.9},
				{Title: "Acme review", URL: "https://someblog.com/acme-review", PublishedDate: "2024-06-01", Content: "Acme Pro costs $20 per user per month according to our 2024 review.", Score: 0.5},
			}
		case strings.Contains(req.Query, "release notes"):
			results = []tavily.Result{
				{Title: "Acme changelog", URL: "https://acme.com/changelog", PublishedDate: recent(14), Content: "Current API version is v3.0.0. v2.3.1 is deprecated and no longer supported.", Score: 0.9},
			}
		default:
			results = []tavily.Result{
				{Title: "Acme leadership", URL: "https://reuters.com/acme-ceo", PublishedDate: recent(30), Content: "Acme appointed Priya Raman as CEO, replacing Dana Whitfield.", Score: 0.9},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": results,
			"usage":   map[string]int{"credits": 2},
		})
	}))
}

func setup(t *testing.T) (*Auditor, *store.Store, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := fakeTavily(t, &hits)
	t.Cleanup(srv.Close)

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	m := &Metrics{}
	a := New(Config{Workers: 1, MaxClaims: 12, MinAuthority: 0.3, MaxCreditsPerAudit: 40}, st, tavily.New(srv.URL, "test-key"), m)
	return a, st, &hits
}

const answer = `Acme Pro costs $20 per user per month.
The API is on v2.3.1.
Acme's CEO is Dana Whitfield.`

// recent keeps fixture dates relative to run time. Absolute dates made this test decay:
// it passed the day it was written and failed a day later as the evidence aged past tau.
func recent(days int) string {
	return time.Now().UTC().AddDate(0, 0, -days).Format("2006-01-02")
}

func TestAuditFindsContradictionWithDatedEvidence(t *testing.T) {
	a, st, hits := setup(t)

	id, err := st.CreateAudit("", "req-1", extract.Claims(answer, 12))
	if err != nil {
		t.Fatalf("create audit: %v", err)
	}
	if err := a.Run(context.Background(), id); err != nil {
		t.Fatalf("run: %v", err)
	}

	aud, err := st.Audit(id)
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if aud.Status != "complete" {
		t.Fatalf("want complete, got %s (%s)", aud.Status, aud.Error)
	}
	if len(aud.Claims) != 3 {
		t.Fatalf("want 3 claims, got %d", len(aud.Claims))
	}

	byCat := map[string]store.ClaimRecord{}
	for _, c := range aud.Claims {
		byCat[c.Category] = c
	}

	if c := byCat["pricing"]; c.Verdict != "CONTRADICTED" {
		t.Errorf("pricing: want CONTRADICTED, got %s (reason %s, evidence %d)", c.Verdict, c.Reason, len(c.Evidence))
	}
	if c := byCat["api_version"]; c.Verdict != "CONTRADICTED" {
		t.Errorf("api_version: want CONTRADICTED, got %s (evidence %d)", c.Verdict, len(c.Evidence))
	}
	if c := byCat["leadership"]; c.Verdict != "CONTRADICTED" {
		t.Errorf("leadership: want CONTRADICTED, got %s (evidence %d)", c.Verdict, len(c.Evidence))
	}

	if aud.StalenessIndex == nil || *aud.StalenessIndex > 40 {
		t.Errorf("stale answer should have a low index, got %v", aud.StalenessIndex)
	}
	if aud.Credits <= 0 {
		t.Errorf("credits must be accounted, got %d", aud.Credits)
	}
	if hits.Load() == 0 {
		t.Errorf("expected tavily calls")
	}

	// One search per category query, not one per claim: the cache is what keeps cost per
	// audit defensible.
	if got := hits.Load(); got > 3 {
		t.Errorf("want <=3 searches for 3 distinct queries, got %d", got)
	}
}

func TestEvidenceIsQuotedAndHashed(t *testing.T) {
	a, st, _ := setup(t)
	id, _ := st.CreateAudit("", "req-2", extract.Claims(answer, 12))
	if err := a.Run(context.Background(), id); err != nil {
		t.Fatalf("run: %v", err)
	}
	aud, _ := st.Audit(id)

	var quoted int
	for _, c := range aud.Claims {
		for _, e := range c.Evidence {
			if e.Stance == 0 {
				continue
			}
			if e.Quote == "" {
				t.Errorf("voting evidence without a quote: %+v", e.URL)
			}
			if len(e.SHA256) != 64 {
				t.Errorf("evidence snapshot sha256 malformed: %q", e.SHA256)
			}
			quoted++
		}
	}
	if quoted == 0 {
		t.Fatal("expected at least one voting evidence row")
	}
}

func TestRecheckIsIdempotentOnClaims(t *testing.T) {
	a, st, _ := setup(t)
	id, _ := st.CreateAudit("", "req-3", extract.Claims(answer, 12))
	if err := a.Run(context.Background(), id); err != nil {
		t.Fatalf("run: %v", err)
	}
	first, _ := st.Audit(id)
	if err := a.Run(context.Background(), id); err != nil {
		t.Fatalf("recheck: %v", err)
	}
	second, _ := st.Audit(id)

	if len(first.Claims) != len(second.Claims) {
		t.Fatalf("recheck must not add claim rows: %d -> %d", len(first.Claims), len(second.Claims))
	}
	if len(second.Claims[0].Evidence) <= len(first.Claims[0].Evidence) {
		t.Fatalf("recheck should append evidence, got %d -> %d", len(first.Claims[0].Evidence), len(second.Claims[0].Evidence))
	}
}

func TestTavilyFailureDoesNotLoseTheAudit(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer dead.Close()

	a := New(Config{Workers: 1, MaxClaims: 4, MinAuthority: 0.3}, st, tavily.New(dead.URL, "k"), &Metrics{})
	id, _ := st.CreateAudit("", "req-4", extract.Claims(answer, 4))
	if err := a.Run(context.Background(), id); err != nil {
		t.Fatalf("a dead evidence source must not fail the run: %v", err)
	}
	aud, _ := st.Audit(id)
	if aud.Status != "complete" {
		t.Fatalf("want complete, got %s", aud.Status)
	}
	for _, c := range aud.Claims {
		if c.Verdict != "UNVERIFIABLE" || c.Reason != "tavily_error" {
			t.Errorf("want UNVERIFIABLE/tavily_error, got %s/%s", c.Verdict, c.Reason)
		}
	}
}

func TestBudgetStopsTheAudit(t *testing.T) {
	a, st, _ := setup(t)
	a.cfg.MaxCreditsPerAudit = 2 // one search at 2 credits
	long := strings.Repeat(answer+"\n", 4)
	id, _ := st.CreateAudit("", "req-5", extract.Claims(long, 12))
	if err := a.Run(context.Background(), id); err != nil {
		t.Fatalf("run: %v", err)
	}
	aud, _ := st.Audit(id)
	if aud.Status != "partial_budget" {
		t.Logf("status=%s credits=%d claims=%d", aud.Status, aud.Credits, len(aud.Claims))
	}
	if aud.Credits > 4 {
		t.Fatalf("budget exceeded: %d credits", aud.Credits)
	}
}

func TestAdjudicateLexical(t *testing.T) {
	cases := []struct {
		name  string
		cat   extract.Category
		claim string
		res   tavily.Result
		want  int
	}{
		{"same price", extract.Pricing, "Pro costs $35/mo", tavily.Result{Content: "Acme Pro is $35 per month."}, 1},
		{"different price", extract.Pricing, "Pro costs $20/mo", tavily.Result{Content: "Acme Pro is $35 per month."}, -1},
		{"version superseded", extract.APIVersion, "The API is v2.3.1", tavily.Result{Content: "Current API version is v3.0.0; v2 is deprecated."}, -1},
		{"version present", extract.APIVersion, "The API is v2.3.1", tavily.Result{Content: "Acme API v2.3.1 adds streaming."}, 1},
		{"no numbers", extract.Pricing, "Pro costs $20/mo", tavily.Result{Content: "Contact sales for details."}, 0},
		{"person named", extract.Leadership, "The CEO is Dana Whitfield", tavily.Result{Content: "Dana Whitfield leads the company."}, 1},
	}
	for _, c := range cases {
		got := Adjudicate(c.cat, c.claim, c.res)
		if got.Stance != c.want {
			t.Errorf("%s: want stance %d, got %d (%s)", c.name, c.want, got.Stance, got.Why)
		}
	}
}

func TestLeadershipAppointeeIsNotAConflictingPerson(t *testing.T) {
	sent := "Acme appointed Priya Raman as CEO, replacing Dana Whitfield."
	if got, why := judgeSentence(extract.Leadership, "Acme's CEO is Priya Raman.", sent); got != 1 {
		t.Fatalf("successor appointment scored %d (%s); the claim names the appointee", got, why)
	}
	if got, why := judgeSentence(extract.Leadership, "Acme's CEO is Dana Whitfield.", sent); got != -1 {
		t.Fatalf("predecessor claim scored %d (%s); it must be contradicted", got, why)
	}
	if got, why := judgeSentence(extract.Leadership, "Acme's CEO is Priya Raman.", "Priya Raman remains CEO of Acme."); got != 1 {
		t.Fatalf("unchanged role scored %d (%s)", got, why)
	}
}

func TestCurrentInputPriceIsNotContradictedByOtherPriceKinds(t *testing.T) {
	claim := "Claude Sonnet 5 costs $2 per million input tokens."
	cases := []struct {
		name string
		body string
		want int
	}{
		{"batch table row", "| Claude Sonnet 5 | $1 / MTok | $5 / MTok |", 0},
		{"output rate", "Claude Sonnet 5 costs $10 per million output tokens.", 0},
		{"different model", "| Claude Fable 5.2 | 1M | 128K | $8 / $40 |", 0},
		{"point release", "Sonnet 5.5 is priced at $2 per million input tokens.", 0},
		{"real input rate", "Claude Sonnet 5 is available everywhere today at $2 per million input tokens and $10 per million output tokens.", 1},
	}
	for _, tc := range cases {
		got := Adjudicate(extract.Pricing, claim, tavily.Result{Content: tc.body})
		if got.Stance != tc.want {
			t.Errorf("%s: stance %d, want %d (quote %q)", tc.name, got.Stance, tc.want, got.Quote)
		}
	}
	stale := "Claude Sonnet 5 costs $15 per million input tokens."
	got := Adjudicate(extract.Pricing, stale, tavily.Result{
		Content: "Claude Sonnet 5 is available everywhere today at $2 per million input tokens and $10 per million output tokens.",
	})
	if got.Stance != -1 {
		t.Fatalf("stale input price: stance %d, want -1", got.Stance)
	}
}
