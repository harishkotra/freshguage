package extract

import "testing"

const sample = `Acme's Pro plan costs $20 per user per month. The API is on v2.3.1 and v1 was deprecated last year.
Their CEO is Dana Whitfield. Under the EU AI Act, fines can reach 7% of global turnover.
Is the free tier still available? Yes, the free tier includes 1,000 credits.`

func TestClaimsSplitsAndClassifies(t *testing.T) {
	got := Claims(sample, 12)
	if len(got) < 4 {
		t.Fatalf("expected at least 4 claims, got %d", len(got))
	}

	want := []Category{Pricing, APIVersion, Leadership, Regulation}
	seen := map[Category]bool{}
	for _, c := range got {
		seen[c.Category] = true
	}
	for _, w := range want {
		if !seen[w] {
			t.Errorf("missing category %s (got %v)", w, seen)
		}
	}

	for _, c := range got {
		if c.ID == "" || c.Text == "" {
			t.Fatalf("claim missing id/text: %+v", c)
		}
		if c.Materiality <= 0 || c.Materiality > 1 {
			t.Errorf("materiality out of range: %v for %q", c.Materiality, c.Text)
		}
	}
}

func TestClaimsKeepsQuantities(t *testing.T) {
	got := Claims("Acme's Pro plan costs $20 per user per month.", 4)
	if len(got) != 1 {
		t.Fatalf("want 1 claim, got %d", len(got))
	}
	found := false
	for _, a := range got[0].Anchors {
		if a == "20" {
			found = true
		}
	}
	if !found {
		t.Errorf("price anchor 20 missing from %v", got[0].Anchors)
	}
}

func TestClaimsAreStable(t *testing.T) {
	a := Claims(sample, 12)
	b := Claims(sample, 12)
	for i := range a {
		if a[i].ID != b[i].ID {
			t.Fatalf("claim ids are not deterministic at %d", i)
		}
	}
}

func TestClaimsRespectsMax(t *testing.T) {
	if n := len(Claims(sample, 2)); n > 2 {
		t.Fatalf("max not respected: %d", n)
	}
}
