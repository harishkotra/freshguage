// Package tavily is the evidence source. It is the only network dependency of the audit
// pipeline, and it is deliberately not on the response path.
package tavily

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/harishkotra/freshgauge/extract"
)

type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

func New(baseURL, apiKey string) *Client {
	if baseURL == "" {
		baseURL = "https://api.tavily.com"
	}
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		HTTP:    &http.Client{Timeout: 15 * time.Second},
	}
}

// Request is the subset of /search we use. The fields exist to encode the one insight this
// project is built on: dynamic pages (pricing, docs) carry old publish dates, so date
// filtering must happen through max_age_hours, never through publish-date filters.
type Request struct {
	Query                 string   `json:"query"`
	Topic                 string   `json:"topic,omitempty"`
	SearchDepth           string   `json:"search_depth,omitempty"`
	MaxResults            int      `json:"max_results,omitempty"`
	IncludeDomains        []string `json:"include_domains,omitempty"`
	IncludePublishedDate  bool     `json:"include_published_date,omitempty"`
	FilterByPublishedDate bool     `json:"filter_by_published_date,omitempty"`
	TimeRange             string   `json:"time_range,omitempty"`
	MaxAgeHours           *int     `json:"max_age_hours,omitempty"`
	ChunksPerSource       int      `json:"chunks_per_source,omitempty"`
	IncludeUsage          bool     `json:"include_usage,omitempty"`
}

type Result struct {
	Title         string  `json:"title"`
	URL           string  `json:"url"`
	Content       string  `json:"content"`
	RawContent    string  `json:"raw_content"`
	PublishedDate string  `json:"published_date"`
	Score         float64 `json:"score"`
}

type searchResp struct {
	Results []Result `json:"results"`
	Usage   struct {
		Credits int `json:"credits"`
	} `json:"usage"`
}

type extractResp struct {
	Results []Result `json:"results"`
	Usage   struct {
		Credits int `json:"credits"`
	} `json:"usage"`
}

func (c *Client) Search(ctx context.Context, req Request) ([]Result, int, error) {
	var out searchResp
	if err := c.post(ctx, "/search", req, &out); err != nil {
		return nil, 0, err
	}
	return out.Results, out.Usage.Credits, nil
}

// Extract fetches full page text. Used only when a search snippet cannot settle a verdict.
func (c *Client) Extract(ctx context.Context, urls []string) ([]Result, int, error) {
	body := map[string]any{
		"urls":          urls,
		"extract_depth": "advanced",
		"include_usage": true,
	}
	var out extractResp
	if err := c.post(ctx, "/extract", body, &out); err != nil {
		return nil, 0, err
	}
	return out.Results, out.Usage.Credits, nil
}

func (c *Client) post(ctx context.Context, path string, body any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(300+rand.Intn(400)) * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.APIKey)

		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("tavily %s: status %d", path, resp.StatusCode)
			continue
		}
		if resp.StatusCode >= 300 {
			return fmt.Errorf("tavily %s: status %d: %s", path, resp.StatusCode, truncate(string(data), 300))
		}
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("tavily %s: bad json: %w", path, err)
		}
		return nil
	}
	return lastErr
}

// Params builds the category-specific query. This function is the thesis of the project:
//   - pricing / limits: force a live fetch (max_age_hours=0) and never filter by publish
//     date, because the live pricing page is the one that goes stale while wearing a 2023
//     publish date.
//   - api_version: release notes are genuinely dated, so a year window is safe.
//   - leadership: news topic, year window, and publish-date filtering is correct here.
//   - regulation: primary legal sources are long-lived; no recency filter, live fetch.
//
// subjectOf pulls the thing a claim is actually about ("GPT-4o costs $5.00 per million
// input tokens" -> "GPT-4o"). Without it every pricing claim searched the vendor's generic
// pricing page and came back with seat prices instead of the API rate being claimed.
func subjectOf(claim string) string {
	stop := map[string]bool{
		"costs": true, "cost": true, "is": true, "are": true, "was": true, "were": true,
		"has": true, "have": true, "supports": true, "support": true, "charges": true,
		"offers": true, "runs": true, "starts": true, "can": true, "will": true,
		"replaced": true, "announced": true, "now": true, "priced": true, "includes": true,
	}
	var out []string
	for _, w := range strings.Fields(claim) {
		clean := strings.Trim(w, ".,;:()\"'")
		lw := strings.ToLower(clean)
		if stop[lw] {
			break
		}
		if lw == "the" || lw == "a" || lw == "an" || clean == "" {
			continue
		}
		out = append(out, clean)
		if len(out) >= 4 {
			break
		}
	}
	return strings.Join(out, " ")
}

func Params(cat extract.Category, claimText, product string, vendorDomain string) Request {
	q := product
	if q == "" {
		q = claimText
	}
	base := Request{SearchDepth: "advanced", MaxResults: 5, IncludeUsage: true, IncludePublishedDate: true}

	live := 0
	switch cat {
	case extract.Pricing, extract.Limits:
		subject := subjectOf(claimText)
		target := q
		if subject != "" && !strings.EqualFold(subject, product) {
			target = strings.TrimSpace(q + " " + subject)
		}
		base.Query = strings.TrimSpace(target + " pricing plans")
		if strings.Contains(strings.ToLower(claimText), "token") {
			base.Query = strings.TrimSpace(target + " API pricing per million tokens")
		}
		if cat == extract.Limits {
			base.Query = strings.TrimSpace(q + " rate limits quota docs")
		}
		base.MaxAgeHours = &live
		base.ChunksPerSource = 3
		if vendorDomain != "" {
			base.IncludeDomains = []string{vendorDomain}
		}
	case extract.APIVersion:
		base.Query = strings.TrimSpace(q + " release notes changelog version")
		base.TimeRange = "year"
		base.ChunksPerSource = 2
		if vendorDomain != "" {
			base.IncludeDomains = []string{vendorDomain}
		}
	case extract.Leadership:
		base.Query = strings.TrimSpace(q + " CEO leadership change")
		base.Topic = "news"
		base.TimeRange = "year"
		base.FilterByPublishedDate = true
	case extract.Regulation:
		base.Query = strings.TrimSpace(q + " official regulation text penalty")
		base.MaxAgeHours = &live
		base.ChunksPerSource = 3
	default:
		base.Query = q
		base.TimeRange = "year"
	}
	return base
}

var pressDomains = []string{
	"reuters.com", "bloomberg.com", "ft.com", "wsj.com", "nytimes.com",
	"techcrunch.com", "theverge.com", "arstechnica.com", "cnbc.com", "bbc.com",
	"apnews.com", "theinformation.com",
}

var aggregateDomains = []string{
	"medium.com", "reddit.com", "quora.com", "dev.to", "hashnode.com",
	"g2.com", "capterra.com", "trustradius.com", "geeksforgeeks.org",
	"w3schools.com", "tutorialspoint.com", "linkedin.com", "youtube.com",
}

// Authority tiers are conservative on purpose: a wrong high-authority tier is how a scorer
// ends up confidently wrong. Every tier is visible in the ledger so it can be disputed.
func Authority(u string, vendorDomain string) float64 {
	parsed, err := url.Parse(u)
	if err != nil {
		return 0.3
	}
	host := strings.ToLower(strings.TrimPrefix(parsed.Host, "www."))
	if vendorDomain != "" && strings.HasSuffix(host, strings.ToLower(strings.TrimPrefix(vendorDomain, "www."))) {
		return 1.0
	}
	path := strings.ToLower(parsed.Path)
	switch {
	case strings.HasSuffix(host, ".gov"), strings.HasSuffix(host, ".gov.uk"),
		strings.HasSuffix(host, ".europa.eu"), strings.HasSuffix(host, ".int"):
		return 1.0
	case strings.Contains(path, "/pricing"), strings.Contains(path, "/changelog"),
		strings.Contains(path, "/releases"), strings.Contains(path, "/docs"):
		return 0.8
	case host == "github.com" && strings.Contains(path, "/releases"):
		return 0.8
	}
	for _, d := range pressDomains {
		if strings.HasSuffix(host, d) {
			return 0.6
		}
	}
	for _, d := range aggregateDomains {
		if strings.HasSuffix(host, d) {
			return 0.4
		}
	}
	return 0.5
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
