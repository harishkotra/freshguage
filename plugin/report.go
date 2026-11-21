package main

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/harishkotra/freshgauge/store"
)

// The report is server-rendered HTML on purpose: no SPA, no build step, no Vercel deploy to
// drift. Open the URL, screenshot it, done. Every number in it comes from the ledger.
var reportTmpl = template.Must(template.New("report").Funcs(template.FuncMap{
	"pct": func(f *float64) string {
		if f == nil {
			return "—"
		}
		return fmt.Sprintf("%.0f", *f)
	},
	"color": func(v string) string {
		switch v {
		case "SUPPORTED":
			return "#1a6b32"
		case "CONTRADICTED":
			return "#a8341f"
		}
		return "#6f6a61"
	},
	"date": func(t *time.Time) string {
		if t == nil {
			return "undated"
		}
		return t.Format("2006-01-02")
	},
	"days": func(f *float64) string {
		if f == nil {
			return "—"
		}
		return fmt.Sprintf("%.0f", *f)
	},
	"short": func(s string) string {
		if len(s) > 220 {
			return s[:220] + "…"
		}
		return s
	},
}).Parse(reportHTML))

type reportView struct {
	Audit   *store.Audit
	Product string
	Now     string
	Stale   int
	Fresh   int
	Unver   int
}

func renderReport(a *store.Audit, product string) []byte {
	v := reportView{Audit: a, Product: product, Now: time.Now().UTC().Format(time.RFC3339)}
	for _, c := range a.Claims {
		switch c.Verdict {
		case "SUPPORTED":
			v.Fresh++
		case "CONTRADICTED":
			v.Stale++
		default:
			v.Unver++
		}
	}
	var buf bytes.Buffer
	if err := reportTmpl.Execute(&buf, v); err != nil {
		return []byte("<pre>report render failed: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	return buf.Bytes()
}

const reportHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>FreshGauge · {{.Audit.ID}}</title>
<style>
:root{color-scheme:light}
*{box-sizing:border-box}
body{margin:0;background:#fbfaf7;color:#1c1b19;font:15px/1.6 -apple-system,BlinkMacSystemFont,"Helvetica Neue",Arial,sans-serif;
     font-variant-numeric:tabular-nums}
.wrap{max-width:860px;margin:0 auto;padding:56px 32px 96px}
h1{font-size:19px;font-weight:600;margin:0 0 3px;letter-spacing:-.005em}
.sub{color:#6f6a61;font-size:12.5px;margin-bottom:26px}
.tiles{display:flex;gap:34px;border-top:1px solid #e2ded4;border-bottom:1px solid #e2ded4;padding:13px 0;margin-bottom:6px}
.tile .n{font-size:21px;font-weight:600;line-height:1.2}
.tile .l{color:#6f6a61;font-size:10.5px;text-transform:uppercase;letter-spacing:.08em;margin-top:4px}
.claim{border-top:1px solid #e2ded4;padding:20px 0 16px}
.head{display:flex;justify-content:space-between;gap:12px;align-items:baseline;margin-bottom:7px}
.cat{color:#8a8478;font-size:10.5px;text-transform:uppercase;letter-spacing:.09em}
.verdict{color:var(--c);font-weight:600;font-size:11.5px;letter-spacing:.07em;text-transform:uppercase}
.claim p{margin:0 0 4px;font-size:15.5px}
.ev{margin-top:9px;font-size:13px;color:#3f3c37;padding-left:14px;border-left:2px solid #e2ded4}
.ev .q{color:#1c1b19}
.ev .m{color:#7a746a;font-size:11.5px;margin-top:3px}
a{color:inherit;text-decoration:underline;text-decoration-color:#c9c3b6;text-underline-offset:2px}
.bar{display:none}
.foot{margin-top:34px;color:#7a746a;font-size:11.5px;border-top:1px solid #e2ded4;padding-top:14px}
</style></head><body><div class="wrap">
<h1>FreshGauge audit {{.Audit.ID}}</h1>
<div class="sub">{{if .Product}}{{.Product}} · {{end}}{{.Audit.ClaimCount}} claims · generated {{.Now}} · ledger-backed, replayable</div>

<div class="tiles">
  <div class="tile"><div class="n" style="color:#f85149">{{.Stale}}</div><div class="l">stale</div></div>
  <div class="tile"><div class="n" style="color:#39d353">{{.Fresh}}</div><div class="l">supported</div></div>
  <div class="tile"><div class="n" style="color:#8b949e">{{.Unver}}</div><div class="l">unverifiable</div></div>
  <div class="tile"><div class="n">{{pct .Audit.StalenessIndex}}</div><div class="l">freshness /100</div></div>
</div>

{{range .Audit.Claims}}
<div class="claim" style="--c:{{color .Verdict}}">
  <div class="head">
    <span class="cat">{{.Category}}</span>
    <span class="verdict">{{.Verdict}}{{if .ExpiresIn}} · expires in {{days .ExpiresIn}}d{{end}}</span>
  </div>
  <p>{{.Text}}</p>
  <div class="bar"><i style="width:{{pct .Score}}%"></i></div>
  {{range .Evidence}}{{if .Quote}}
  <div class="ev">
    <div class="q">“{{short .Quote}}”</div>
    <div class="m">{{date .Published}} · authority {{printf "%.2f" .Authority}} · {{if eq .Stance -1}}contradicts{{else}}supports{{end}} · <a href="{{.URL}}">{{.URL}}</a> · sha256:{{printf "%.12s" .SHA256}}</div>
  </div>
  {{end}}{{end}}
  {{if .Caveats}}<div class="m" style="color:#d29922;font-size:11px;margin-top:8px">caveats: {{range .Caveats}}{{.}} {{end}}</div>{{end}}
</div>
{{end}}

<div class="foot">
Source of truth: the plugin's SQLite ledger. Every quote above is a verbatim span of a
fetched page, stored with its publish date and content hash. Audit another answer with
<code>POST /audit</code> on the plugin's admin port and diff the two reports.
</div>
</div></body></html>`

var _ = strings.TrimSpace
