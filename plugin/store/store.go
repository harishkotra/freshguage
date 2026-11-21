// Package store is the audit ledger. Everything the plugin decides is written here first,
// so a verdict can be re-derived later from the evidence that produced it.
package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/harishkotra/freshgauge/extract"
	_ "modernc.org/sqlite"
)

type Store struct{ db *sql.DB }

type Audit struct {
	ID             string        `json:"audit_id"`
	CreatedAt      time.Time     `json:"created_at"`
	Model          string        `json:"model"`
	Status         string        `json:"status"`
	ClaimCount     int           `json:"claim_count"`
	StalenessIndex *float64      `json:"staleness_index,omitempty"`
	ExpiresInDays  *float64      `json:"expires_in_days,omitempty"`
	Credits        int           `json:"tavily_credits"`
	Error          string        `json:"error,omitempty"`
	Claims         []ClaimRecord `json:"claims"`
}

type ClaimRecord struct {
	ID          string        `json:"claim_id"`
	Text        string        `json:"text"`
	Category    string        `json:"category"`
	Materiality float64       `json:"materiality"`
	Verdict     string        `json:"verdict"`
	Score       *float64      `json:"freshness"`
	Reason      string        `json:"reason,omitempty"`
	Caveats     []string      `json:"caveats,omitempty"`
	ExpiresIn   *float64      `json:"expires_in_days,omitempty"`
	Evidence    []EvidenceRow `json:"evidence"`
}

type EvidenceRow struct {
	URL       string     `json:"url"`
	Authority float64    `json:"authority"`
	Published *time.Time `json:"published_date,omitempty"`
	Fetched   time.Time  `json:"fetched_at"`
	SHA256    string     `json:"snapshot_sha256"`
	Quote     string     `json:"quote"`
	Stance    int        `json:"stance"`
	Credits   int        `json:"tavily_credits"`
}

const schema = `
PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=5000;

CREATE TABLE IF NOT EXISTS audits (
  id TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL,
  model TEXT,
  request_id TEXT,
  status TEXT NOT NULL,
  claim_count INTEGER NOT NULL DEFAULT 0,
  staleness_index REAL,
  expires_in_days REAL,
  credits INTEGER NOT NULL DEFAULT 0,
  error TEXT
);

CREATE TABLE IF NOT EXISTS claims (
  audit_id TEXT NOT NULL,
  id TEXT NOT NULL,
  ord INTEGER NOT NULL,
  text TEXT NOT NULL,
  category TEXT NOT NULL,
  materiality REAL NOT NULL,
  verdict TEXT,
  score REAL,
  reason TEXT,
  caveats TEXT,
  expires_in REAL,
  PRIMARY KEY (audit_id, id)
);

CREATE TABLE IF NOT EXISTS evidence (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  audit_id TEXT NOT NULL,
  claim_id TEXT NOT NULL,
  url TEXT NOT NULL,
  authority REAL NOT NULL,
  published INTEGER,
  fetched INTEGER NOT NULL,
  sha256 TEXT NOT NULL,
  quote TEXT NOT NULL,
  stance INTEGER NOT NULL,
  credits INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_evidence_claim ON evidence(audit_id, claim_id);
CREATE INDEX IF NOT EXISTS idx_audits_status ON audits(status);
`

func Open(path string) (*Store, error) {
	// A fresh checkout has no db/ directory yet, and sqlite reports a bare
	// "unable to open database file (14)" when the parent is missing. Create it.
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db dir %s: %w", dir, err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // sqlite + WAL writes are serialized anyway; avoids lock churn
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// PriorContradiction is a contradiction the gateway has already adjudicated. Reusing it on
// the response path is what makes in-flight correction affordable: the correction costs zero
// Tavily credits and adds no network latency, because the evidence is already in the ledger.
type PriorContradiction struct {
	Claim     string
	URL       string
	Quote     string
	Published int64
	Authority float64
	VerdictAt int64
}

// PriorContradictions returns recent CONTRADICTED claims with the strongest supporting
// evidence, newest first. Read-only and network-free, so it is safe inside a response hook.
func (s *Store) PriorContradictions(sinceUnix int64, limit int) ([]PriorContradiction, error) {
	rows, err := s.db.Query(
		`SELECT c.text, e.url, e.quote, COALESCE(e.published, 0), e.authority, a.created_at
		 FROM claims c
		 JOIN audits a ON a.id = c.audit_id
		 JOIN evidence e ON e.audit_id = c.audit_id AND e.claim_id = c.id
		 WHERE c.verdict = 'CONTRADICTED' AND e.stance = -1 AND a.created_at >= ?
		 ORDER BY a.created_at DESC, e.authority DESC LIMIT ?`, sinceUnix, limit)
	if err != nil {
		return nil, err
	}
	// Single-connection pool: drain and close before anything else touches the handle.
	var out []PriorContradiction
	for rows.Next() {
		var p PriorContradiction
		if err := rows.Scan(&p.Claim, &p.URL, &p.Quote, &p.Published, &p.Authority, &p.VerdictAt); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	err = rows.Err()
	rows.Close()
	return out, err
}

func newID(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func (s *Store) CreateAudit(model, requestID string, claims []extract.Claim) (string, error) {
	id := newID("a_")
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`INSERT INTO audits(id, created_at, model, request_id, status, claim_count) VALUES(?,?,?,?,?,?)`,
		id, time.Now().Unix(), model, requestID, "pending", len(claims)); err != nil {
		return "", err
	}
	for i, c := range claims {
		if _, err := tx.Exec(
			`INSERT INTO claims(audit_id, id, ord, text, category, materiality) VALUES(?,?,?,?,?,?)`,
			id, c.ID, i, c.Text, string(c.Category), c.Materiality); err != nil {
			return "", err
		}
	}
	return id, tx.Commit()
}

func (s *Store) SetStatus(id, status, errMsg string) error {
	_, err := s.db.Exec(`UPDATE audits SET status=?, error=? WHERE id=?`, status, errMsg, id)
	return err
}

func (s *Store) AddEvidence(auditID, claimID string, e EvidenceRow) error {
	var pub any
	if e.Published != nil {
		pub = e.Published.Unix()
	}
	_, err := s.db.Exec(
		`INSERT INTO evidence(audit_id, claim_id, url, authority, published, fetched, sha256, quote, stance, credits)
		 VALUES(?,?,?,?,?,?,?,?,?,?)`,
		auditID, claimID, e.URL, e.Authority, pub, e.Fetched.Unix(), e.SHA256, e.Quote, e.Stance, e.Credits)
	return err
}

func (s *Store) SetClaimResult(auditID, claimID, verdict string, score *float64, reason string, caveats []string, expires *float64) error {
	cav, _ := json.Marshal(caveats)
	var sc any
	if score != nil {
		sc = *score
	}
	_, err := s.db.Exec(
		`UPDATE claims SET verdict=?, score=?, reason=?, caveats=?, expires_in=? WHERE audit_id=? AND id=?`,
		verdict, sc, reason, string(cav), zeroIfNil(expires), auditID, claimID)
	return err
}

func zeroIfNil(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

// Finish writes the answer-level rollup. It is called once per audit, after every claim row.
func (s *Store) Finish(auditID, status string, index, expires *float64, credits int) error {
	_, err := s.db.Exec(
		`UPDATE audits SET status=?, staleness_index=?, expires_in_days=?, credits=? WHERE id=?`,
		status, zeroIfNil(index), zeroIfNil(expires), credits, auditID)
	return err
}

func (s *Store) Audit(id string) (*Audit, error) {
	row := s.db.QueryRow(
		`SELECT id, created_at, COALESCE(model,''), status, claim_count, staleness_index, expires_in_days, credits, COALESCE(error,'')
		 FROM audits WHERE id=?`, id)
	a := &Audit{}
	var created int64
	var idx, exp sql.NullFloat64
	if err := row.Scan(&a.ID, &created, &a.Model, &a.Status, &a.ClaimCount, &idx, &exp, &a.Credits, &a.Error); err != nil {
		return nil, err
	}
	a.CreatedAt = time.Unix(created, 0).UTC()
	if idx.Valid {
		v := idx.Float64
		a.StalenessIndex = &v
	}
	if exp.Valid {
		v := exp.Float64
		a.ExpiresInDays = &v
	}

	rows, err := s.db.Query(
		`SELECT id, text, category, materiality, COALESCE(verdict,''), score, COALESCE(reason,''), COALESCE(caveats,'[]'), expires_in
		 FROM claims WHERE audit_id=? ORDER BY ord`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		c := ClaimRecord{}
		var sc, ex sql.NullFloat64
		var cav string
		if err := rows.Scan(&c.ID, &c.Text, &c.Category, &c.Materiality, &c.Verdict, &sc, &c.Reason, &cav, &ex); err != nil {
			return nil, err
		}
		if sc.Valid {
			v := sc.Float64
			c.Score = &v
		}
		if ex.Valid {
			v := ex.Float64
			c.ExpiresIn = &v
		}
		_ = json.Unmarshal([]byte(cav), &c.Caveats)
		a.Claims = append(a.Claims, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Close the claims cursor before issuing the evidence queries. This store runs on a
	// single connection, so a nested query while a cursor is open deadlocks.
	rows.Close()

	for i := range a.Claims {
		ev, err := s.evidenceFor(id, a.Claims[i].ID)
		if err != nil {
			return nil, err
		}
		a.Claims[i].Evidence = ev
	}
	return a, nil
}

func (s *Store) evidenceFor(auditID, claimID string) ([]EvidenceRow, error) {
	rows, err := s.db.Query(
		`SELECT url, authority, published, fetched, sha256, quote, stance, credits
		 FROM evidence WHERE audit_id=? AND claim_id=? ORDER BY id DESC`, auditID, claimID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []EvidenceRow
	for rows.Next() {
		var e EvidenceRow
		var pub sql.NullInt64
		var fetched int64
		if err := rows.Scan(&e.URL, &e.Authority, &pub, &fetched, &e.SHA256, &e.Quote, &e.Stance, &e.Credits); err != nil {
			return nil, err
		}
		if pub.Valid {
			t := time.Unix(pub.Int64, 0).UTC()
			e.Published = &t
		}
		e.Fetched = time.Unix(fetched, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// Expiring lists audits whose answers are closest to going stale — the SLO surface.
func (s *Store) Expiring(withinDays float64, limit int) ([]*Audit, error) {
	rows, err := s.db.Query(
		`SELECT id FROM audits WHERE expires_in_days IS NOT NULL AND expires_in_days <= ? ORDER BY expires_in_days ASC LIMIT ?`,
		withinDays, limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()

	var out []*Audit
	for _, id := range ids {
		a, err := s.Audit(id)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// Recent returns the newest audits, newest first.
func (s *Store) Recent(limit int) ([]*Audit, error) {
	rows, err := s.db.Query(`SELECT id FROM audits ORDER BY created_at DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()

	out := make([]*Audit, 0, len(ids))
	for _, id := range ids {
		a, err := s.Audit(id)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

type Counts struct {
	Audits       int            `json:"audits"`
	Claims       int            `json:"claims"`
	Verdicts     map[string]int `json:"verdicts"`
	Credits      int            `json:"tavily_credits"`
	Unverifiable int            `json:"unverifiable"`
}

func (s *Store) Counts() (Counts, error) {
	c := Counts{Verdicts: map[string]int{}}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM audits`).Scan(&c.Audits); err != nil {
		return c, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM claims WHERE verdict IS NOT NULL`).Scan(&c.Claims); err != nil {
		return c, err
	}
	rows, err := s.db.Query(`SELECT verdict, COUNT(*) FROM claims WHERE verdict IS NOT NULL GROUP BY verdict`)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		var n int
		if err := rows.Scan(&v, &n); err != nil {
			return c, err
		}
		c.Verdicts[v] = n
		if v == "UNVERIFIABLE" {
			c.Unverifiable = n
		}
	}
	_ = s.db.QueryRow(`SELECT COALESCE(SUM(credits),0) FROM audits`).Scan(&c.Credits)
	return c, nil
}
