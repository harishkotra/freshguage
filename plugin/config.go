package main

import (
	"encoding/json"
	"fmt"
	"os"
)

// Config is the plugin's slice of the Bifrost config file. Bifrost hands the plugin its
// `config` object as map[string]any, so this struct is the contract with config.json.
type Config struct {
	TavilyAPIKey       string  `json:"tavily_api_key"`
	TavilyAPIKeyEnv    string  `json:"tavily_api_key_env"`
	TavilyBaseURL      string  `json:"tavily_base_url"`
	DBPath             string  `json:"db_path"`
	Workers            int     `json:"workers"`
	MaxClaims          int     `json:"max_claims_per_answer"`
	MinAuthority       float64 `json:"min_authority"`
	VendorDomain       string  `json:"vendor_domain"`
	Product            string  `json:"product"`
	MaxCreditsPerAudit int     `json:"max_credits_per_audit"`
	AdjudicatorModel   string  `json:"adjudicator_model"`
	ReanswerModel      string  `json:"reanswer_model"`
	GatewayURL         string  `json:"gateway_url"`
	GatewayKey         string  `json:"gateway_key"`
	ShadowMode         bool    `json:"shadow_mode"`
	// ResponseMode controls what the plugin is allowed to do to a live completion.
	// "shadow" (default): audit only, never touch the answer. "correct": append a dated
	// correction block to answers whose claims the ledger has already adjudicated as
	// CONTRADICTED. Correction is served from SQLite, so it costs no Tavily credits and
	// adds no network hop to the response path.
	ResponseMode            string `json:"response_mode"`
	CorrectionMaxAgeHours   int    `json:"correction_max_age_hours"`
	MaxCorrectionsPerAnswer int    `json:"max_corrections_per_answer"`
	// GroundingMode makes the gateway act *before* the model answers: "off" leaves the request
	// untouched, "brief" prepends a dated evidence brief so the model has current facts instead
	// of stale memory. This is the only mode that adds a network hop, so it is opt-in and
	// time-boxed.
	GroundingMode      string `json:"grounding_mode"`
	GroundingTimeoutMS int    `json:"grounding_timeout_ms"`
	GroundingMaxSource int    `json:"grounding_max_sources"`
	ListenAddr         string `json:"listen_addr"`
}

func defaults() Config {
	return Config{
		TavilyAPIKeyEnv:         "TAVILY_API_KEY",
		TavilyBaseURL:           "https://api.tavily.com",
		DBPath:                  "./data/freshness.db",
		Workers:                 3,
		MaxClaims:               12,
		MinAuthority:            0.35,
		MaxCreditsPerAudit:      40,
		ShadowMode:              true,
		ResponseMode:            "shadow",
		CorrectionMaxAgeHours:   24,
		MaxCorrectionsPerAnswer: 3,
	}
}

func parseConfig(raw any) (Config, error) {
	cfg := defaults()
	if raw != nil {
		b, err := json.Marshal(raw)
		if err != nil {
			return cfg, fmt.Errorf("config not serializable: %w", err)
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			return cfg, fmt.Errorf("config decode: %w", err)
		}
	}
	if cfg.TavilyAPIKey == "" {
		cfg.TavilyAPIKey = os.Getenv(cfg.TavilyAPIKeyEnv)
	}
	if cfg.Workers <= 0 {
		cfg.Workers = 3
	}
	if cfg.ResponseMode != "correct" {
		cfg.ResponseMode = "shadow"
	}
	if cfg.CorrectionMaxAgeHours <= 0 {
		cfg.CorrectionMaxAgeHours = 24
	}
	if cfg.MaxCorrectionsPerAnswer <= 0 {
		cfg.MaxCorrectionsPerAnswer = 3
	}
	if cfg.GroundingMode != "brief" {
		cfg.GroundingMode = "off"
	}
	if cfg.GroundingTimeoutMS <= 0 {
		cfg.GroundingTimeoutMS = 4000
	}
	if cfg.GroundingMaxSource <= 0 {
		cfg.GroundingMaxSource = 4
	}
	if cfg.MaxClaims <= 0 {
		cfg.MaxClaims = 12
	}
	if cfg.MinAuthority <= 0 {
		cfg.MinAuthority = 0.35
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:8091"
	}
	if cfg.GatewayURL == "" {
		if port := os.Getenv("PORT"); port != "" {
			cfg.GatewayURL = "http://127.0.0.1:" + port + "/v1"
		} else {
			cfg.GatewayURL = "http://127.0.0.1:8080/v1"
		}
	}
	return cfg, nil
}

// MarshalConfigForStorage is called by Bifrost when persisting plugin config. The Tavily key
// is stripped here so it never lands in the gateway's config store.
func MarshalConfigForStorage(m map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for k, v := range m {
		if k == "tavily_api_key" || k == "gateway_key" {
			continue
		}
		out[k] = v
	}
	return out, nil
}

// RedactConfig is the version shown in the UI/logs. Same signature as
// MarshalConfigForStorage: the loader casts both to func(map[string]any) (map[string]any, error),
// and a mismatch aborts the whole plugin load.
func RedactConfig(m map[string]any) (map[string]any, error) {
	out, err := MarshalConfigForStorage(m)
	if err != nil {
		return out, err
	}
	out["tavily_api_key"] = "[REDACTED]"
	return out, nil
}
