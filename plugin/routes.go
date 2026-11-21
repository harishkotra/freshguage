package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/harishkotra/freshgauge/extract"
	"github.com/maximhq/bifrost/core/schemas"
)

func (p *Plugin) handle(req *schemas.HTTPRequest) *schemas.HTTPResponse {
	path := req.Path
	path = strings.TrimPrefix(path, "/v1")
	path = strings.TrimPrefix(path, "/freshness")
	path = strings.TrimSuffix(path, "/")
	if path == "" {
		path = "/"
	}

	switch {
	case req.Method == "GET" && path == "/health":
		return p.health()
	case req.Method == "GET" && (path == "/stats" || path == "/metrics"):
		return p.stats()
	case req.Method == "GET" && path == "/expiring":
		return p.expiring(req)
	case req.Method == "GET" && strings.HasSuffix(path, ".html"):
		return p.report(strings.TrimSuffix(strings.TrimPrefix(path, "/audit/"), ".html"))
	case req.Method == "GET" && strings.HasPrefix(path, "/audit/"):
		return p.getAudit(strings.TrimPrefix(path, "/audit/"))
	case req.Method == "POST" && strings.HasPrefix(path, "/audit/") && strings.HasSuffix(path, "/recheck"):
		return p.recheck(strings.TrimSuffix(strings.TrimPrefix(path, "/audit/"), "/recheck"))
	case req.Method == "POST" && strings.HasPrefix(path, "/audit/") && strings.HasSuffix(path, "/reanswer"):
		return p.reanswer(req, strings.TrimSuffix(strings.TrimPrefix(path, "/audit/"), "/reanswer"))
	case req.Method == "POST" && path == "/audit":
		return p.auditText(req)
	case req.Method == "GET" && path == "/audits":
		return p.recent(req)
	}
	return jsonErr(404, "unknown freshness route: "+req.Method+" "+req.Path)
}

func (p *Plugin) health() *schemas.HTTPResponse {
	status := "ok"
	if p.cfg.TavilyAPIKey == "" {
		status = "degraded: no tavily key"
	}
	return jsonOK(map[string]any{
		"plugin":        pluginName,
		"status":        status,
		"uptime_s":      int(time.Since(p.started).Seconds()),
		"db":            p.cfg.DBPath,
		"tavily":        p.cfg.TavilyAPIKey != "",
		"shadow":        p.cfg.ShadowMode,
		"workers":       p.cfg.Workers,
		"max_claims":    p.cfg.MaxClaims,
		"adjudicator":   adjudicatorName(p.cfg.AdjudicatorModel),
		"gateway_url":   p.cfg.GatewayURL,
	})
}

func adjudicatorName(model string) string {
	if model == "" {
		return "lexical"
	}
	return "lexical+" + model
}

func (p *Plugin) stats() *schemas.HTTPResponse {
	counts, err := p.st.Counts()
	if err != nil {
		return jsonErr(500, err.Error())
	}
	return jsonOK(map[string]any{
		"ledger":            counts,
		"searches":          p.m.Searches.Load(),
		"tavily_credits":    p.m.Credits.Load(),
		"model_calls":       p.m.Models.Load(),
		"queue_depth":       p.m.QueueDepth.Load(),
		"dropped":           p.m.Dropped.Load(),
		"corrections":       p.m.Corrections.Load(),
		"grounded_requests": p.m.Grounded.Load(),
		"source":            "freshgauge plugin counters since start",
		"ledger_is_durable": true,
	})
}

func (p *Plugin) expiring(req *schemas.HTTPRequest) *schemas.HTTPResponse {
	days := 30.0
	if v := req.CaseInsensitiveQueryLookup("days"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			days = f
		}
	}
	audits, err := p.st.Expiring(days, 100)
	if err != nil {
		return jsonErr(500, err.Error())
	}
	return jsonOK(map[string]any{
		"within_days": days,
		"count":       len(audits),
		"audits":      audits,
	})
}

func (p *Plugin) getAudit(id string) *schemas.HTTPResponse {
	if !validID(id) {
		return jsonErr(400, "bad audit id")
	}
	aud, err := p.st.Audit(id)
	if err != nil {
		return jsonErr(404, "no such audit: "+id)
	}
	return jsonOK(aud)
}

func (p *Plugin) report(id string) *schemas.HTTPResponse {
	if !validID(id) {
		return jsonErr(400, "bad audit id")
	}
	aud, err := p.st.Audit(id)
	if err != nil {
		return jsonErr(404, "no such audit: "+id)
	}
	return &schemas.HTTPResponse{
		StatusCode: 200,
		Headers:    map[string]string{"Content-Type": "text/html; charset=utf-8"},
		Body:       renderReport(aud, p.cfg.Product),
	}
}

func (p *Plugin) recheck(id string) *schemas.HTTPResponse {
	if !validID(id) {
		return jsonErr(400, "bad audit id")
	}
	if _, err := p.st.Audit(id); err != nil {
		return jsonErr(404, "no such audit: "+id)
	}
	if err := p.aud.Run(p.ctx, id); err != nil {
		return jsonErr(500, err.Error())
	}
	aud, err := p.st.Audit(id)
	if err != nil {
		return jsonErr(500, err.Error())
	}
	return jsonOK(map[string]any{"rechecked": true, "audit": aud})
}

func (p *Plugin) reanswer(req *schemas.HTTPRequest, id string) *schemas.HTTPResponse {
	if !validID(id) {
		return jsonErr(400, "bad audit id")
	}
	aud, err := p.st.Audit(id)
	if err != nil {
		return jsonErr(404, "no such audit: "+id)
	}
	var body struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(req.Body, &body)
	model := body.Model
	if model == "" {
		model = p.cfg.ReanswerModel
	}
	if model == "" {
		model = p.cfg.AdjudicatorModel
	}
	if model == "" || p.cfg.GatewayURL == "" {
		return jsonErr(503, "reanswer needs a configured model and gateway_url; this build answers verdicts without one")
	}
	out, err := p.aud.Reanswer(p.ctx, aud, model)
	if err != nil {
		return jsonErr(502, err.Error())
	}
	return jsonOK(map[string]any{"audit_id": id, "model": model, "patched": out})
}

// auditText audits an arbitrary answer. This is the bench entry point and the demo fallback:
// it produces an audit without needing a provider key on the gateway.
func (p *Plugin) auditText(req *schemas.HTTPRequest) *schemas.HTTPResponse {
	var body struct {
		Text         string `json:"text"`
		Product      string `json:"product"`
		VendorDomain string `json:"vendor_domain"`
		Wait         bool   `json:"wait"`
	}
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return jsonErr(400, "body must be JSON: {\"text\":\"...\"}")
	}
	if len(strings.TrimSpace(body.Text)) < 20 {
		return jsonErr(400, "text too short to audit")
	}
	claims := extract.Claims(body.Text, p.cfg.MaxClaims)
	if len(claims) == 0 {
		return jsonOK(map[string]any{"claims": 0, "note": "no time-sensitive claims found"})
	}

	if body.Product != "" || body.VendorDomain != "" {
		p.aud.SetProductHint(body.Product, body.VendorDomain)
	}

	id, err := p.st.CreateAudit("", "direct-"+time.Now().UTC().Format("150405.000"), claims)
	if err != nil {
		return jsonErr(500, err.Error())
	}
	if !body.Wait {
		p.aud.Enqueue(id)
		return jsonOK(map[string]any{"audit_id": id, "claims": len(claims), "status": "pending"})
	}
	if err := p.aud.Run(p.ctx, id); err != nil {
		return jsonErr(500, err.Error())
	}
	aud, err := p.st.Audit(id)
	if err != nil {
		return jsonErr(500, err.Error())
	}
	return jsonOK(aud)
}

func (p *Plugin) recent(req *schemas.HTTPRequest) *schemas.HTTPResponse {
	limit := 20
	if v := req.CaseInsensitiveQueryLookup("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	audits, err := p.st.Recent(limit)
	if err != nil {
		return jsonErr(500, err.Error())
	}
	return jsonOK(map[string]any{"count": len(audits), "audits": audits})
}

func validID(id string) bool {
	if len(id) < 4 || len(id) > 40 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func jsonOK(v any) *schemas.HTTPResponse {
	b, _ := json.MarshalIndent(v, "", "  ")
	return &schemas.HTTPResponse{
		StatusCode: 200,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       b,
	}
}

func jsonErr(code int, msg string) *schemas.HTTPResponse {
	b, _ := json.Marshal(map[string]string{"error": msg})
	return &schemas.HTTPResponse{
		StatusCode: code,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       b,
	}
}
