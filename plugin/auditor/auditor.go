// Package auditor runs the shadow-mode verification pass.
//
// It is deliberately outside the request path: the hook stores the claims it extracted and
// returns, this package drains a queue and calls Tavily. Nothing here can add latency to a
// completion a user is waiting on.
package auditor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/harishkotra/freshgauge/extract"
	"github.com/harishkotra/freshgauge/score"
	"github.com/harishkotra/freshgauge/store"
	"github.com/harishkotra/freshgauge/tavily"
)

type Config struct {
	Workers            int
	MaxClaims          int
	MinAuthority       float64
	VendorDomain       string
	ProductHint        string
	MaxCreditsPerAudit int
	AdjudicatorModel   string
	GatewayURL         string
	GatewayKey         string
}

type Metrics struct {
	Audits     atomic.Int64
	Claims     atomic.Int64
	Searches   atomic.Int64
	Credits    atomic.Int64
	Models     atomic.Int64
	QueueDepth atomic.Int64
	Dropped    atomic.Int64
	// Corrections counts answers the gateway rewrote in flight from its own ledger.
	Corrections atomic.Int64
	// Grounded counts requests the pre-hook rewrote with a dated evidence brief.
	Grounded atomic.Int64
}

type Auditor struct {
	cfg  Config
	st   *store.Store
	tv   *tavily.Client
	m    *Metrics
	jobs chan string

	wg     sync.WaitGroup
	closed atomic.Bool

	hintMu sync.RWMutex
}

// SetProductHint lets a caller narrow the search space per request (the demo product, the
// bench's company) without restarting the plugin.
func (a *Auditor) SetProductHint(product, vendorDomain string) {
	a.hintMu.Lock()
	defer a.hintMu.Unlock()
	if product != "" {
		a.cfg.ProductHint = product
	}
	if vendorDomain != "" {
		a.cfg.VendorDomain = vendorDomain
	}
}

func (a *Auditor) hints() (string, string) {
	a.hintMu.RLock()
	defer a.hintMu.RUnlock()
	return a.cfg.ProductHint, a.cfg.VendorDomain
}

func New(cfg Config, st *store.Store, tv *tavily.Client, m *Metrics) *Auditor {
	if cfg.Workers <= 0 {
		cfg.Workers = 3
	}
	return &Auditor{
		cfg:  cfg,
		st:   st,
		tv:   tv,
		m:    m,
		jobs: make(chan string, 512),
	}
}

func (a *Auditor) Start(ctx context.Context) {
	for i := 0; i < a.cfg.Workers; i++ {
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case id, ok := <-a.jobs:
					if !ok {
						return
					}
					a.m.QueueDepth.Add(-1)
					if err := a.Run(ctx, id); err != nil {
						_ = a.st.SetStatus(id, "failed", err.Error())
					}
				}
			}
		}()
	}
}

func (a *Auditor) Stop() {
	if a.closed.Swap(true) {
		return
	}
	close(a.jobs)
	a.wg.Wait()
}

// Enqueue never blocks the caller. If the queue is saturated the audit is marked failed
// rather than silently dropped, because a missing row would make the bench numbers lie.
func (a *Auditor) Enqueue(id string) {
	if a.closed.Load() {
		_ = a.st.SetStatus(id, "failed", "plugin shutting down")
		return
	}
	select {
	case a.jobs <- id:
		a.m.QueueDepth.Add(1)
	default:
		a.m.Dropped.Add(1)
		_ = a.st.SetStatus(id, "failed", "audit queue full")
	}
}

// Run verifies every claim in one audit.
func (a *Auditor) Run(ctx context.Context, auditID string) error {
	aud, err := a.st.Audit(auditID)
	if err != nil {
		return err
	}
	_ = a.st.SetStatus(auditID, "running", "")
	a.m.Audits.Add(1)

	now := time.Now().UTC()
	product, vendor := a.hints()
	credits := 0
	budgetHit := false
	cache := map[string][]tavily.Result{}
	var scored []score.ClaimScore
	var minExpiry *float64

	for _, c := range aud.Claims {
		cat := extract.Category(c.Category)
		params := tavily.Params(cat, c.Text, product, vendor)
		key := params.Query + "|" + params.TimeRange + "|" + fmt.Sprint(len(params.IncludeDomains))

		results, ok := cache[key]
		if !ok {
			if a.cfg.MaxCreditsPerAudit > 0 && credits >= a.cfg.MaxCreditsPerAudit {
				budgetHit = true
				break
			}
			fetched, cr, err := a.tv.Search(ctx, params)
			if err != nil {
				// One failed claim must not lose the audit; it becomes unverifiable with a reason.
				_ = a.st.SetClaimResult(auditID, c.ID, score.Unverifiable, nil, "tavily_error", []string{truncate(err.Error(), 120)}, nil)
				continue
			}
			credits += cr
			a.m.Searches.Add(1)
			a.m.Credits.Add(int64(cr))
			results = fetched
			cache[key] = results
		}

		var rows []score.Evidence
		var recorded int
		for _, r := range results {
			auth := tavily.Authority(r.URL, vendor)
			if auth < a.cfg.MinAuthority {
				continue
			}
			v := Adjudicate(cat, c.Text, r)
			if v.Stance == 0 && a.cfg.AdjudicatorModel != "" {
				if mv, err := a.modelAdjudicate(ctx, cat, c.Text, r); err == nil {
					v = mv
					a.m.Models.Add(1)
				}
			}
			// Keep the ledger complete enough to explain a verdict, small enough to read:
			// every voting row, plus at most one silent row as provenance for UNVERIFIABLE.
			if v.Stance == 0 && recorded > 0 {
				continue
			}
			pub := parseDate(r.PublishedDate)
			body := r.Content
			if body == "" {
				body = r.RawContent
			}
			row := store.EvidenceRow{
				URL:       r.URL,
				Authority: auth,
				Published: pub,
				Fetched:   now,
				SHA256:    hash(body),
				Quote:     v.Quote,
				Stance:    v.Stance,
				Credits:   credits,
			}
			if err := a.st.AddEvidence(auditID, c.ID, row); err != nil {
				return err
			}
			recorded++
			rows = append(rows, score.Evidence{
				URL:       r.URL,
				Authority: auth,
				Published: deref(pub),
				Fetched:   now,
				Quote:     v.Quote,
				Stance:    v.Stance,
			})
		}

		res := score.Evaluate(cat, rows, now)
		var exp *float64
		if res.Score != nil {
			e := score.ExpiresInDays(cat, *res.Score)
			exp = &e
			scored = append(scored, score.ClaimScore{Score: res.Score, Materiality: c.Materiality, Category: cat})
			if minExpiry == nil || e < *minExpiry {
				minExpiry = &e
			}
		}
		if err := a.st.SetClaimResult(auditID, c.ID, res.Verdict, res.Score, res.Reason, res.Caveats, exp); err != nil {
			return err
		}
	}

	idx, n := score.StalenessIndex(scored)
	var idxPtr *float64
	if n > 0 {
		idxPtr = &idx
	}
	status := "complete"
	if budgetHit {
		status = "partial_budget"
	}
	return a.st.Finish(auditID, status, idxPtr, minExpiry, credits)
}

func deref(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// parseDate accepts the shapes Tavily returns. An unparseable date is treated as "no date",
// which the scorer surfaces as a caveat rather than inventing a timestamp.
func parseDate(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z07:00", "2006-01-02", "Jan 2, 2006", "January 2, 2006", "2006/01/02"} {
		if t, err := time.Parse(layout, s); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return nil
}
