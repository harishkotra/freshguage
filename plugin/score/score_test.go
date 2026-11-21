package score

import (
	"math"
	"testing"
	"time"

	"github.com/harishkotra/freshgauge/extract"
)

func daysAgo(n float64) time.Time { return time.Now().UTC().Add(-time.Duration(n*24) * time.Hour) }

func TestFreshContradictionWins(t *testing.T) {
	now := time.Now().UTC()
	pub := daysAgo(2)
	res := Evaluate(extract.Pricing, []Evidence{
		{URL: "https://old.blog/x", Authority: 0.5, Published: daysAgo(500), Quote: "Pro is $20/mo", Stance: 1},
		{URL: "https://acme.com/pricing", Authority: 1.0, Published: pub, Quote: "Pro is $35/mo", Stance: -1},
	}, now)

	if res.Verdict != Contradicted {
		t.Fatalf("want CONTRADICTED, got %s (%s)", res.Verdict, res.Reason)
	}
	if res.Score == nil || *res.Score >= 40 {
		t.Fatalf("stale claim should score low, got %v", res.Score)
	}
}

func TestOldContradictionCannotOutvoteVendor(t *testing.T) {
	now := time.Now().UTC()
	res := Evaluate(extract.Pricing, []Evidence{
		{URL: "https://acme.com/pricing", Authority: 1.0, Published: daysAgo(1), Quote: "Pro is $35/mo", Stance: -1},
		{URL: "https://acme.com/pricing", Authority: 1.0, Published: daysAgo(0), Quote: "Pro is $20/mo", Stance: 1},
	}, now)
	if res.Verdict != Supported {
		t.Fatalf("freshest strongest evidence should win, got %s", res.Verdict)
	}
}

func TestNoEvidenceIsUnverifiableAndScored(t *testing.T) {
	res := Evaluate(extract.Leadership, nil, time.Now().UTC())
	if res.Verdict != Unverifiable {
		t.Fatalf("want UNVERIFIABLE, got %s", res.Verdict)
	}
	if res.Score != nil {
		t.Fatalf("unverifiable claim must not carry a score, got %v", *res.Score)
	}
	if res.Reason != "no_dated_evidence" {
		t.Fatalf("want reason no_dated_evidence, got %q", res.Reason)
	}
}

func TestSilentStanceCannotDecide(t *testing.T) {
	res := Evaluate(extract.Pricing, []Evidence{
		{URL: "x", Authority: 1.0, Published: daysAgo(0), Quote: "", Stance: 2},
		{URL: "y", Authority: 1.0, Published: daysAgo(0), Quote: "something", Stance: 0},
	}, time.Now().UTC())
	if res.Verdict != Unverifiable {
		t.Fatalf("evidence without a quote must not decide a verdict, got %s", res.Verdict)
	}
}

func TestUndatedSourceIsCaveated(t *testing.T) {
	res := Evaluate(extract.Pricing, []Evidence{
		{URL: "https://acme.com/pricing", Authority: 1.0, Fetched: time.Now().UTC(), Quote: "Pro is $35/mo", Stance: -1},
	}, time.Now().UTC())
	if res.Verdict != Contradicted {
		t.Fatalf("live-fetched undated page should still be able to contradict, got %s", res.Verdict)
	}
	var found bool
	for _, c := range res.Caveats {
		if c == "undated_source_dated_at_fetch" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected undated caveat, got %v", res.Caveats)
	}
}

func TestRecencyDecaysWithTau(t *testing.T) {
	now := time.Now().UTC()
	// Age the evidence by the category's own half-life: hardcoding a day count silently
	// re-tests whatever Tau happened to be when the test was written.
	e := Evidence{Authority: 1, Published: daysAgo(Tau(extract.Pricing)), Stance: 1}
	got := Recency(e, extract.Pricing, now)
	if math.Abs(got-0.3679) > 0.01 {
		t.Fatalf("one tau should decay to ~0.368, got %f", got)
	}
	if Recency(e, extract.Regulation, now) <= got {
		t.Fatalf("slower-moving category must decay slower")
	}
}

func TestExpiresInDaysIsMonotonic(t *testing.T) {
	lo := ExpiresInDays(extract.Pricing, 30)
	hi := ExpiresInDays(extract.Pricing, 90)
	if lo <= hi {
		t.Fatalf("lower freshness must expire sooner: f=30 -> %v, f=90 -> %v", lo, hi)
	}
	if ExpiresInDays(extract.Pricing, 100) != 0 {
		t.Fatalf("a perfect score has no expiry")
	}
}

func TestStalenessIndexIgnoresUnverifiable(t *testing.T) {
	ten := 10.0
	ninety := 90.0
	idx, n := StalenessIndex([]ClaimScore{
		{Score: &ten, Materiality: 1, Category: extract.Pricing},
		{Score: nil, Materiality: 1, Category: extract.Leadership},
		{Score: &ninety, Materiality: 1, Category: extract.Pricing},
	})
	if n != 2 {
		t.Fatalf("want 2 scored claims, got %d", n)
	}
	if idx != 50 {
		t.Fatalf("want materiality-weighted mean 50, got %v", idx)
	}
}
