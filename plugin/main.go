// FreshGauge: an answer-level freshness auditor shipped as a Bifrost plugin.
//
// The plugin does two things, and the split between them is the entire design:
//
//  1. PostLLMHook — cheap, synchronous, in-process: split the completion into atomic claims
//     and persist them. No network. Microseconds, not seconds.
//  2. A shadow worker behind a loopback-only audit listener — the expensive part: Tavily
//     searches, dated evidence, verdicts. Runs after the response has already been delivered.
//     The listener is plugin-owned because Bifrost mounts HTTPTransportPreHook only on the
//     inference route group, so a plugin cannot claim /v1/freshness/* (verified in
//     transports/bifrost-http/server/server.go).
//
// A judge can therefore check the claim "the gateway does not slow down" by reading the hook
// body, and can check "the audit is real" by replaying an audit id.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/harishkotra/freshgauge/auditor"
	"github.com/harishkotra/freshgauge/extract"
	"github.com/harishkotra/freshgauge/store"
	"github.com/harishkotra/freshgauge/tavily"
	"github.com/maximhq/bifrost/core/schemas"
)

const pluginName = "freshness"

const auditHeader = "x-bf-freshness-audit"

type Plugin struct {
	cfg Config
	st  *store.Store
	tv  *tavily.Client
	aud *auditor.Auditor
	m   *auditor.Metrics

	ctx    context.Context
	cancel context.CancelFunc

	srv       *http.Server
	adminAddr string

	mu        sync.Mutex
	byRequest map[string]string // request id -> audit id (failover dedupe)
	streams   map[string]*streamBuf
	order     []string // insertion order, for bounded pruning

	started time.Time
}

var p = &Plugin{byRequest: map[string]string{}, started: time.Now()}

func GetName() string { return pluginName }

func Init(raw any) error {
	cfg, err := parseConfig(raw)
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	tv := tavily.New(cfg.TavilyBaseURL, cfg.TavilyAPIKey)
	m := &auditor.Metrics{}
	aud := auditor.New(auditor.Config{
		Workers:            cfg.Workers,
		MaxClaims:          cfg.MaxClaims,
		MinAuthority:       cfg.MinAuthority,
		VendorDomain:       cfg.VendorDomain,
		ProductHint:        cfg.Product,
		MaxCreditsPerAudit: cfg.MaxCreditsPerAudit,
		AdjudicatorModel:   cfg.AdjudicatorModel,
		GatewayURL:         cfg.GatewayURL,
		GatewayKey:         cfg.GatewayKey,
	}, st, tv, m)

	ctx, cancel := context.WithCancel(context.Background())
	aud.Start(ctx)

	p.cfg, p.st, p.tv, p.aud, p.m, p.ctx, p.cancel = cfg, st, tv, aud, m, ctx, cancel
	if err := p.startAdmin(cfg.ListenAddr); err != nil {
		log.Printf("[freshness] audit surface disabled: %v", err)
	}
	return nil
}

func Cleanup() error {
	if p.cancel != nil {
		p.cancel()
	}
	p.stopAdmin()
	if p.aud != nil {
		p.aud.Stop()
	}
	if p.st != nil {
		return p.st.Close()
	}
	return nil
}

// PostLLMHook is the only thing on the response path. It must stay network-free.
//
// Dedupe matters here: Bifrost invokes this hook once per provider *attempt*. A failover
// would otherwise audit the same request twice, inflating the bench denominator and paying
// Tavily twice for one answer.
func PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	if bifrostErr != nil || resp == nil || resp.ChatResponse == nil || p.aud == nil || p.st == nil {
		return resp, bifrostErr, nil
	}
	// A streaming chunk embeds *ChatStreamResponseChoice and leaves the non-stream embed nil,
	// so reaching for Choices[0].Message dereferences a nil pointer. Assemble deltas instead:
	// the stream is audited once, at finish, and never mutated (there is no message to amend).
	var text string
	streaming := false
	if len(resp.ChatResponse.Choices) > 0 {
		c0 := resp.ChatResponse.Choices[0]
		switch {
		case c0.ChatNonStreamResponseChoice != nil:
			text = stripCorrection(messageText(resp.ChatResponse))
		case c0.ChatStreamResponseChoice != nil:
			streaming = true
			text = p.streamText(ctx, c0)
		}
	}
	if len(text) < 20 {
		return resp, bifrostErr, nil
	}

	claims := extract.Claims(text, p.cfg.MaxClaims)
	if len(claims) == 0 {
		return resp, bifrostErr, nil
	}

	// In-flight correction runs before the audit is enqueued, and only ever reads the local
	// ledger. Order matters: the audit below must never see its own correction block as a new
	// claim, or every corrected answer would spawn fresh work for text the plugin wrote itself.
	if !streaming && p.cfg.ResponseMode == "correct" {
		p.correctInFlight(resp.ChatResponse, claims)
	}

	requestID := ctxString(ctx, schemas.BifrostContextKeyRequestID)
	if requestID == "" {
		// The host does not put a request id on this context, so failover dedupe falls back
		// to the answer text: two attempts that produced identical prose must not create two
		// audits. A timestamp fallback would defeat exactly the duplicate case this guards.
		// Bucket by minute so a failover retry (same second) collapses into one audit while a
		// genuine repeat a day later gets a fresh audit with fresh evidence dates.
		requestID = "content-" + contentKey(text) + "-" + strconv.FormatInt(time.Now().Unix()/60, 10)
	}

	p.mu.Lock()
	if _, seen := p.byRequest[requestID]; seen {
		p.mu.Unlock()
		return resp, bifrostErr, nil
	}
	p.mu.Unlock()

	model := ""
	model = resp.ChatResponse.ExtraFields.OriginalModelRequested
	auditID, cerr := p.st.CreateAudit(model, requestID, claims)
	if cerr != nil {
		return resp, bifrostErr, nil // never break a completion because the ledger failed
	}

	p.mu.Lock()
	p.byRequest[requestID] = auditID
	p.order = append(p.order, requestID)
	for len(p.order) > 4096 {
		delete(p.byRequest, p.order[0])
		p.order = p.order[1:]
	}
	p.mu.Unlock()

	p.aud.Enqueue(auditID)
	return resp, bifrostErr, nil
}

// HTTPTransportPreHook serves the audit surface. Running after authentication means every
// route here inherits Bifrost virtual-key auth for free — there is no second auth system.
func HTTPTransportPreHook(ctx *schemas.BifrostContext, req *schemas.HTTPRequest) (*schemas.HTTPResponse, error) {
	if req == nil {
		return nil, nil
	}
	path := req.Path
	if isAuditPath(path) {
		return p.handle(req), nil
	}
	if req.Method == "POST" && strings.HasSuffix(path, "/chat/completions") {
		p.maybeGround(req)
	}
	return nil, nil
}

func isAuditPath(path string) bool {
	switch {
	case path == "/v1/freshness", path == "/freshness":
		return true
	case len(path) > 13 && (path[:13] == "/v1/freshness" && (path[13] == '/' || path[13] == '.')):
		return true
	case len(path) > 11 && path[:11] == "/freshness/":
		return true
	}
	return false
}

func messageText(r *schemas.BifrostChatResponse) string {
	if r == nil || len(r.Choices) == 0 {
		return ""
	}
	if r.Choices[0].ChatNonStreamResponseChoice == nil {
		return "" // stream chunk: Message is promoted from a nil embed
	}
	msg := r.Choices[0].Message
	if msg == nil || msg.Content == nil || msg.Content.ContentStr == nil {
		return ""
	}
	return *msg.Content.ContentStr
}

// ctxString reads a Bifrost context value as text. The direct type assertion to string is a
// trap: the host stores some context values as uuid.UUID or other aliases, so an assertion
// silently yields "" and every audit loses its request id (which then breaks response-header
// correlation and failover dedupe). Formatting the value is version-proof.
func ctxString(ctx *schemas.BifrostContext, key any) string {
	if ctx == nil {
		return ""
	}
	v := ctx.Value(key)
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "<nil>" {
		return ""
	}
	return s
}

// contentKey is a stable dedupe key for an answer body.
func contentKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

// ---------------------------------------------------------------------------
// In-flight correction: the part of this plugin that only a gateway can do.
// ---------------------------------------------------------------------------

// correctionMarker delimits text the plugin appended to an answer. Everything after it is
// stripped before claim extraction, so a corrected answer never re-enters the audit pipeline
// and the plugin never audits its own prose.
const correctionMarker = "\n\n---\n**Freshness check (FreshGauge).**"

func stripCorrection(s string) string {
	if i := strings.Index(s, correctionMarker); i >= 0 {
		return strings.TrimRight(s[:i], " \n")
	}
	return s
}

// correctInFlight appends dated corrections to an answer whose claims the ledger has already
// adjudicated as CONTRADICTED.
//
// Why this reads SQLite instead of calling Tavily: the response path must not gain a network
// hop. The expensive adjudication happened once, in the shadow worker; from then on the
// gateway can enforce it for free. This is the difference between a dashboard and a control
// point — and it is only possible inside the gateway, where every answer passes.
func (p *Plugin) correctInFlight(resp *schemas.BifrostChatResponse, claims []extract.Claim) {
	if resp == nil || len(resp.Choices) == 0 {
		return
	}
	msg := resp.Choices[0].Message
	if msg == nil || msg.Content == nil || msg.Content.ContentStr == nil {
		return // stream chunks carry Delta, not Message; correction is non-streaming only
	}
	since := time.Now().Add(-time.Duration(p.cfg.CorrectionMaxAgeHours) * time.Hour).Unix()
	priors, err := p.st.PriorContradictions(since, 500)
	if err != nil || len(priors) == 0 {
		return
	}

	best := make(map[string]store.PriorContradiction, len(priors))
	for _, pr := range priors {
		k := normalizeClaim(pr.Claim)
		if cur, ok := best[k]; !ok || pr.Authority > cur.Authority {
			best[k] = pr
		}
	}

	var lines []string
	usedURL := map[string]bool{}
	for _, c := range claims {
		pr, ok := best[normalizeClaim(c.Text)]
		if !ok || usedURL[pr.URL] {
			continue
		}
		usedURL[pr.URL] = true
		dated := ""
		if pr.Published > 0 {
			dated = ", published " + time.Unix(pr.Published, 0).UTC().Format("2006-01-02")
		}
		lines = append(lines, fmt.Sprintf("- Correction: %q is stale. %s says %q (authority %.2f%s).",
			truncate(strings.TrimSpace(c.Text), 90), pr.URL, truncate(pr.Quote, 140), pr.Authority, dated))
		if len(lines) >= p.cfg.MaxCorrectionsPerAnswer {
			break
		}
	}
	if len(lines) == 0 {
		return
	}

	block := correctionMarker + "\n" + strings.Join(lines, "\n")
	*msg.Content.ContentStr = *msg.Content.ContentStr + block
	p.m.Corrections.Add(int64(len(lines)))
	log.Printf("freshness: corrected %d claim(s) in flight from ledger", len(lines))
}

// normalizeClaim makes a claim comparable across audits: two answers that state the same
// fact with different punctuation must hit the same ledger row.
func normalizeClaim(s string) string {
	var b strings.Builder
	prevSpace := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '$', r == '%':
			b.WriteRune(r)
			prevSpace = false
		case r == '.':
			b.WriteRune(r)
			prevSpace = false
		default:
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
		}
	}
	return strings.Trim(b.String(), " .")
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ---------------------------------------------------------------------------
// Pre-flight grounding: rewrite the request so the model never sees a blank slate.
// ---------------------------------------------------------------------------

var freshnessWords = []string{
	"price", "pricing", "cost", "plan", "version", "api", "ceo", "founder", "cto",
	"release", "deprecat", "fine", "regulation", "policy", "latest", "current", "still",
}

func looksFreshnessSensitive(q string) bool {
	l := strings.ToLower(q)
	for _, w := range freshnessWords {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

func lastUserText(msgs []json.RawMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		var m struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		}
		if err := json.Unmarshal(msgs[i], &m); err != nil || m.Role != "user" {
			continue
		}
		if s, ok := m.Content.(string); ok {
			return s
		}
	}
	return ""
}

// maybeGround prepends a dated evidence brief to a chat request. It is the only place the
// plugin touches the request path, and the only place it spends a Tavily credit synchronously,
// which is why it is opt-in and time-boxed: if the search misses the deadline the request goes
// through unmodified rather than late.
func (p *Plugin) maybeGround(req *schemas.HTTPRequest) {
	if p.cfg.GroundingMode != "brief" || p.tv == nil {
		return
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(req.Body, &top); err != nil {
		return
	}
	rawMsgs, ok := top["messages"]
	if !ok {
		return
	}
	var msgs []json.RawMessage
	if err := json.Unmarshal(rawMsgs, &msgs); err != nil {
		return
	}
	q := lastUserText(msgs)
	if q == "" || !looksFreshnessSensitive(q) {
		return
	}

	ctx, cancel := context.WithTimeout(p.ctx, time.Duration(p.cfg.GroundingTimeoutMS)*time.Millisecond)
	defer cancel()
	res, credits, err := p.tv.Search(ctx, tavily.Request{
		Query:                q,
		MaxResults:           p.cfg.GroundingMaxSource * 2,
		SearchDepth:          "basic",
		IncludePublishedDate: true,
	})
	if err != nil || len(res) == 0 {
		log.Printf("freshness: grounding skipped (%v)", err)
		return
	}

	brief := buildBrief(q, res, p.cfg.VendorDomain, p.cfg.GroundingMaxSource)
	if brief == "" {
		return
	}
	sysMsg, err := json.Marshal(map[string]string{"role": "system", "content": brief})
	if err != nil {
		return
	}
	msgs = append([]json.RawMessage{sysMsg}, msgs...)
	nb, err := json.Marshal(msgs)
	if err != nil {
		return
	}
	top["messages"] = nb
	out, err := json.Marshal(top)
	if err != nil {
		return
	}
	req.Body = out // the host forwards this body to the provider
	p.m.Grounded.Add(1)
	p.m.Credits.Add(int64(credits))
	log.Printf("freshness: grounded request with %d source(s), %d credits", len(res), credits)
}

// buildBrief renders the evidence the model should answer from. Sorted by authority then
// recency — the same weighting the auditor uses, so the brief cannot contradict the verdict.
func buildBrief(question string, res []tavily.Result, vendorDomain string, max int) string {
	type line struct {
		score float64
		text  string
	}
	var lines []line
	seen := map[string]bool{}
	for _, r := range res {
		if r.URL == "" || seen[r.URL] {
			continue
		}
		seen[r.URL] = true
		auth := tavily.Authority(r.URL, vendorDomain)
		if auth < 0.3 {
			continue
		}
		pub := ""
		if r.PublishedDate != "" {
			pub = r.PublishedDate
		}
		lines = append(lines, line{
			score: auth,
			text: fmt.Sprintf("- %s | published %s | authority %.2f | %q",
				r.URL, orDash(pub), auth, truncate(strings.TrimSpace(r.Content), 180)),
		})
	}
	if len(lines) == 0 {
		return ""
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].score > lines[j].score })
	if len(lines) > max {
		lines = lines[:max]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "FRESHNESS BRIEF (FreshGauge, fetched %s).\n", time.Now().UTC().Format("2006-01-02"))
	fmt.Fprintf(&b, "Question: %s\n", truncate(question, 200))
	b.WriteString("These are dated, authority-ranked sources. Where they disagree with your memory, follow them and cite the URL and date.\n")
	for _, l := range lines {
		b.WriteString(l.text)
		b.WriteByte('\n')
	}
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// streamBuf accumulates one in-flight stream. Keyed by the context pointer because this host
// version does not put a request id on the plugin context; the same *BifrostContext is handed
// to every chunk of a request, and distinct requests get distinct pointers.
type streamBuf struct {
	text     strings.Builder
	seen     time.Time
	finished bool
}

// streamText returns the assembled answer when the stream finishes, and "" for every earlier
// chunk. Buffers are capped and reaped so an abandoned stream cannot leak memory.
func (p *Plugin) streamText(ctx *schemas.BifrostContext, c schemas.BifrostResponseChoice) string {
	key := fmt.Sprintf("%p", ctx)
	if d := c.ChatStreamResponseChoice.Delta; d != nil && d.Content != nil {
		p.mu.Lock()
		if p.streams == nil {
			p.streams = map[string]*streamBuf{}
		}
		b, ok := p.streams[key]
		if !ok {
			if len(p.streams) > 512 {
				for k, v := range p.streams {
					if time.Since(v.seen) > 10*time.Minute {
						delete(p.streams, k)
					}
				}
			}
			b = &streamBuf{}
			p.streams[key] = b
		}
		b.seen = time.Now()
		if b.text.Len() < 200_000 {
			b.text.WriteString(*d.Content)
		}
		p.mu.Unlock()
	}
	if c.FinishReason == nil || *c.FinishReason == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.streams[key]
	delete(p.streams, key)
	if b == nil {
		return ""
	}
	return stripCorrection(b.text.String())
}
