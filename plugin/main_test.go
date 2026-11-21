package main

import (
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

func TestStripCorrectionRemovesOnlyPluginProse(t *testing.T) {
	base := "Acme Pro costs $20 per user per month."
	got := stripCorrection(base + correctionMarker + "\n- Correction: nonsense")
	if got != base {
		t.Fatalf("stripCorrection kept plugin prose: %q", got)
	}
	if stripCorrection(base) != base {
		t.Fatalf("stripCorrection mangled an uncorrected answer")
	}
}

func TestNormalizeClaimMatchesParaphrasePunctuationOnly(t *testing.T) {
	a := normalizeClaim("Acme Pro costs $20 per user per month.")
	b := normalizeClaim("acme pro COSTS $20 per user per month")
	if a != b {
		t.Fatalf("same claim normalised differently: %q vs %q", a, b)
	}
	c := normalizeClaim("Acme Pro costs $35 per user per month.")
	if a == c {
		t.Fatalf("different prices must not collide")
	}
}

func TestLooksFreshnessSensitive(t *testing.T) {
	if !looksFreshnessSensitive("What does Acme Pro cost?") {
		t.Fatal("pricing question not detected")
	}
	if looksFreshnessSensitive("Write me a haiku about the sea") {
		t.Fatal("non-factual question flagged")
	}
}

func TestStreamTextAssemblesDeltasAndAuditsOnce(t *testing.T) {
	p := &Plugin{}
	ctx := &schemas.BifrostContext{}
	chunk := func(s string, fin *string) schemas.BifrostResponseChoice {
		return schemas.BifrostResponseChoice{
			FinishReason: fin,
			ChatStreamResponseChoice: &schemas.ChatStreamResponseChoice{
				Delta: &schemas.ChatStreamResponseChoiceDelta{Content: &s},
			},
		}
	}
	if got := p.streamText(ctx, chunk("Acme Pro costs ", nil)); got != "" {
		t.Fatalf("mid-stream chunk must not produce an answer, got %q", got)
	}
	stop := "stop"
	got := p.streamText(ctx, chunk("$20 per user per month.", &stop))
	if got != "Acme Pro costs $20 per user per month." {
		t.Fatalf("assembled %q", got)
	}
	if len(p.streams) != 0 {
		t.Fatalf("stream buffer not reaped: %d entries", len(p.streams))
	}
}

func TestMessageTextSurvivesStreamChunk(t *testing.T) {
	// Choices embed *ChatNonStreamResponseChoice; on a stream chunk it is nil, and reading
	// .Message through the nil embed panicked once per chunk before this guard existed.
	r := &schemas.BifrostChatResponse{Choices: []schemas.BifrostResponseChoice{{
		ChatStreamResponseChoice: &schemas.ChatStreamResponseChoice{},
	}}}
	if got := messageText(r); got != "" {
		t.Fatalf("stream chunk yielded text %q", got)
	}
}
