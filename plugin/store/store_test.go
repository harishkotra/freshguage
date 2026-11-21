package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/harishkotra/freshgauge/extract"
)

// seed writes one audited claim with one piece of evidence and a verdict.
func seed(t *testing.T, s *Store, text, verdict string, stance int, authority float64) string {
	t.Helper()
	claims := []extract.Claim{{ID: "c_" + text[:4], Text: text, Category: extract.Pricing, Materiality: 1}}
	id, err := s.CreateAudit("gpt-4o-mini", "req-"+text[:4], claims)
	if err != nil {
		t.Fatalf("CreateAudit: %v", err)
	}
	pub := time.Now().AddDate(0, 0, -20)
	if err := s.AddEvidence(id, claims[0].ID, EvidenceRow{
		URL: "https://acme.com/pricing", Authority: authority, Published: &pub,
		Fetched: time.Now(), SHA256: "deadbeef", Quote: "Acme Pro is $35 per user per month.",
		Stance: stance, Credits: 2,
	}); err != nil {
		t.Fatalf("AddEvidence: %v", err)
	}
	if err := s.SetClaimResult(id, claims[0].ID, verdict, nil, "different_price", nil, nil); err != nil {
		t.Fatalf("SetClaimResult: %v", err)
	}
	return id
}

func TestOpenCreatesMissingParentDirectory(t *testing.T) {
	// A fresh checkout has no db/ directory; sqlite otherwise reports a bare
	// "unable to open database file (14)" and the plugin never loads.
	path := filepath.Join(t.TempDir(), "nested", "deeper", "ledger.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open on a missing parent: %v", err)
	}
	defer s.Close()
}

func TestPriorContradictionsOnlyReturnsContradictingEvidence(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	seed(t, s, "Acme Pro costs $20 per user per month.", "CONTRADICTED", -1, 1.0)
	seed(t, s, "Acme Pro is $35 per user per month.", "SUPPORTED", 1, 1.0)
	// A contradicting source that does not actually oppose the claim must not be reused.
	seed(t, s, "Acme Pro costs $99 per user per month.", "CONTRADICTED", 1, 0.4)

	priors, err := s.PriorContradictions(time.Now().Add(-24*time.Hour).Unix(), 50)
	if err != nil {
		t.Fatalf("PriorContradictions: %v", err)
	}
	if len(priors) != 1 {
		t.Fatalf("want exactly 1 reusable contradiction, got %d: %+v", len(priors), priors)
	}
	if priors[0].URL != "https://acme.com/pricing" || priors[0].Quote == "" {
		t.Fatalf("correction would have no citable evidence: %+v", priors[0])
	}
	if priors[0].Authority != 1.0 {
		t.Fatalf("authority not carried through: %v", priors[0].Authority)
	}
}

func TestPriorContradictionsRespectsTheAgeWindow(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	seed(t, s, "Acme Pro costs $20 per user per month.", "CONTRADICTED", -1, 1.0)

	// A window that starts in the future excludes everything: corrections must never be
	// served from evidence the operator has aged out.
	priors, err := s.PriorContradictions(time.Now().Add(time.Hour).Unix(), 50)
	if err != nil {
		t.Fatalf("PriorContradictions: %v", err)
	}
	if len(priors) != 0 {
		t.Fatalf("age window ignored: %+v", priors)
	}
}
