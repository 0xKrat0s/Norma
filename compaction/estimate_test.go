package compaction

import (
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

// legacyEstimate replicates the OLD estimator (flat chars/4, count's 4/3 scale)
// so tests can pin the safety and accuracy properties against the previous
// behavior.
func legacyEstimate(msgs []llm.Message) int {
	chars := 0
	for _, m := range msgs {
		for _, b := range m.Content {
			chars += legacyBlockChars(b)
		}
	}
	return chars / 4 * 4 / 3
}

func legacyBlockChars(b llm.ContentBlock) int {
	switch b.Type {
	case llm.BlockText:
		return len(b.Text)
	case llm.BlockThinking:
		return len(b.Thinking)
	case llm.BlockToolUse:
		return len(b.Name) + len(b.Input)
	case llm.BlockToolResult:
		n := 0
		for _, cb := range b.Content {
			n += legacyBlockChars(cb)
		}
		return n
	default:
		return len(b.Text)
	}
}

// --- textTokens classification: exact table ---

func TestTextTokensProseTable(t *testing.T) {
	cases := []struct {
		name string
		s    string
		want int // == len/4: single prose region
	}{
		{"short", "aaaa", 1},
		{"sentence", "the quick brown fox jumps over the lazy dog today", 12}, // 49/4
		{"no long words", "we moved the fix back into the main file so the test runs", 14},
		{"empty", "", 0},
	}
	for _, tc := range cases {
		if got := textTokens(tc.s); got != tc.want {
			t.Errorf("%s: textTokens=%d, want %d", tc.name, got, tc.want)
		}
	}
	// Prose with long words splits into regions but every region prices as
	// prose: total must stay below the old chars/3 pricing.
	s := "Turn 0: investigate the failing test and suggest a fix. Context: the harness schedules tool calls concurrently."
	if got := textTokens(s); got >= len(s)/3 {
		t.Errorf("prose priced at or above legacy chars/3: %d vs %d", got, len(s)/3)
	}
}

func TestTextTokensDenseTable(t *testing.T) {
	cases := []struct {
		name string
		s    string
		want func(int) int
	}{
		// Blob runs price at blobTokNum/blobTokDen (~1.43 chars/token,
		// measured o200k_base base64/alnum density) when high-entropy; low
		// entropy runs and structural regions price at denseCharsPerToken
		// (legacy chars/3 parity).
		{"base64", strings.Repeat("Ab3dEf7hJk9mNp1qRs4tUv6wXy0Bc2dEf", 3), func(n int) int { return n * blobTokNum / blobTokDen }},
		{"repeated padding", strings.Repeat("x", 96), func(n int) int { return n / denseCharsPerToken }},
		{"hex hash", strings.Repeat("deadbeef", 8), func(n int) int { return n / denseCharsPerToken }},
		{"pretty json", "{\n    \"name\": \"handler\",\n    \"count\": 42,\n    \"active\": true\n}", func(n int) int { return n / denseCharsPerToken }},
		{"minified js", "function(e,t){return e.map(r=>r.id).filter(n=>n>0).join(\",\")}", func(n int) int { return n / denseCharsPerToken }},
		{"html", `<div class="container"><span data-id="1">x</span><a href="/next">next</a></div>`, func(n int) int { return n / denseCharsPerToken }},
	}
	for _, tc := range cases {
		// Every case must classify as dense: no long letter run, dense-region
		// sized, non-letter share above the threshold (or a blob run).
		if got := textTokens(tc.s); got != tc.want(len(tc.s)) {
			t.Errorf("%s: textTokens=%d, want %d", tc.name, got, tc.want(len(tc.s)))
		}
	}
}

func TestTextTokensMultibytePricesAsDense(t *testing.T) {
	// CJK runs ~1 token per 3-byte rune; multibyte counts as non-letter so it
	// prices at denseCharsPerToken, matching reality.
	s := strings.Repeat("日本語のテキスト", 4) // 36 runes = 108 bytes, no ASCII letters
	if got := textTokens(s); got != len(s)/3 {
		t.Errorf("CJK textTokens=%d, want %d", got, len(s)/3)
	}
}

func TestTextTokensMixedString(t *testing.T) {
	// Prose around a base64 blob: the blob prices at blob rate, the prose prose.
	prose := "Here is the credential: "
	blob := strings.Repeat("Ab3dEf7hJk9mNp1qRs4tUv6wXy0Bc2dEf", 1) // 33 chars, high entropy → blob pricing
	want := len(prose)/proseCharsPerToken + len(blob)*blobTokNum/blobTokDen
	s := prose + blob
	if got := textTokens(s); got != want {
		t.Errorf("mixed textTokens=%d, want %d", got, want)
	}
}

// Blob pricing accuracy, anchored to a real tokenizer: tiktoken o200k_base on
// random (non-repeating) base64 of 4000 chars yields 2722 tokens (~1.47
// chars/token). The blob rate must land within ±10% of that, and strictly
// above the legacy chars/3 estimate (1333).
func TestTextTokensBlobAccuracy(t *testing.T) {
	blob := strings.Repeat("Ab3dEf7hJk9mNp1qRs4tUv6wXy0Bc2dEf", 4000/33*33+7) // 4004 chars
	got := textTokens(blob)
	real := 2722 * len(blob) / 4000 // scale the measured count to this length
	if got*10 < real*9 || got > real*11/10 {
		t.Errorf("blob pricing off: got=%d, measured o200k_base=%d", got, real)
	}
	if legacy := len(blob) / 3; got <= legacy {
		t.Errorf("blob priced at/below legacy chars/3: got=%d legacy=%d", got, legacy)
	}
}

// --- block-level wiring ---

func TestEstimateTokensBlocksDense(t *testing.T) {
	blob := strings.Repeat("YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXo=", 3) // base64 tool payload
	msgs := []llm.Message{
		{Role: llm.RoleUser, Content: []llm.ContentBlock{
			{Type: llm.BlockToolResult, ToolUseID: "t1", Content: []llm.ContentBlock{
				llm.TextBlock(blob),
			}},
		}},
	}
	newTok, legacy := EstimateTokens(msgs), legacyEstimate(msgs)
	if newTok < legacy {
		t.Fatalf("dense content estimated LOWER than legacy: new=%d legacy=%d", newTok, legacy)
	}
}

// The non-negotiable safety property: for dense content the new estimator never
// lands below the old one. Region-priced payloads (JSON/HTML) hold legacy
// parity at chars/3; blob-priced payloads (base64/hex) price ABOVE legacy, since
// real blob density (~1.5 chars/token measured) makes the old chars/3 a 50%
// under-estimate.
func TestEstimateTokensDenseNeverBelowLegacy(t *testing.T) {
	b64 := strings.Repeat("abcdefghijklmnopqrstuvwxyZ0123456789+/", 4)
	hex := strings.Repeat("0123456789abcdef", 8)
	miniJSON := `{"rows":[{"id":1,"name":"a","ts":1700000000},{"id":2,"name":"b","ts":1700000001}],"total":2}`
	prettyJSON := "{\n  \"compilerOptions\": {\n    \"target\": \"ES2022\",\n    \"strict\": true\n  }\n}"
	minifiedHTML := `<html><head><meta charset="utf-8"><title>t</title></head><body><p>hi</p></body></html>`
	minifiedJS := `const f=(a,b)=>{let c=a.map(x=>x*y).reduce((p,q)=>p+q,0);return{sum:c,len:a.length}}`
	payloads := map[string]string{
		"base64": b64, "hex": hex, "minified-json": miniJSON,
		"pretty-json": prettyJSON, "minified-html": minifiedHTML, "minified-js": minifiedJS,
	}
	for name, s := range payloads {
		msgs := []llm.Message{llm.UserText(s)}
		newTok, legacy := EstimateTokens(msgs), legacyEstimate(msgs)
		if newTok < legacy {
			t.Errorf("%s: new=%d < legacy=%d (under-estimate of dense content)", name, newTok, legacy)
		}
		// And as a tool_result payload, the shape MicroCompact actually sees.
		msgs = []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{
			{Type: llm.BlockToolResult, ToolUseID: "t", Content: []llm.ContentBlock{llm.TextBlock(s)}},
		}}}
		if newTok, legacy := EstimateTokens(msgs), legacyEstimate(msgs); newTok < legacy {
			t.Errorf("%s (tool_result): new=%d < legacy=%d", name, newTok, legacy)
		}
	}
}

// Dense tool_use inputs (the other dense block type) stay at or above legacy.
func TestEstimateTokensDenseToolUseNotBelowLegacy(t *testing.T) {
	in := []byte(`{"content":"` + strings.Repeat("xY3zQ7wK9", 8) + `","mode":"create"}`)
	msgs := []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
		{Type: llm.BlockToolUse, ID: "t1", Name: "Write", Input: in},
	}}}
	if newTok, legacy := EstimateTokens(msgs), legacyEstimate(msgs); newTok < legacy {
		t.Fatalf("dense tool_use: new=%d < legacy=%d", newTok, legacy)
	}
}

// The accuracy win: prose-heavy transcripts price materially lower than legacy,
// matching real ~4-5 chars/token tokenizer behavior instead of chars/3.
func TestEstimateTokensProseBelowLegacy(t *testing.T) {
	msgs := benchConv(50, 3)
	newTok, legacy := EstimateTokens(msgs), legacyEstimate(msgs)
	if newTok >= legacy {
		t.Fatalf("prose-heavy transcript not priced lower: new=%d legacy=%d", newTok, legacy)
	}
	if newTok*5 > legacy*4 {
		t.Errorf("prose win too small: new=%d legacy=%d (want new <= 0.8*legacy)", newTok, legacy)
	}
}

// End-to-end: the Compactor's gate uses the new pricing, so a prose-heavy
// working set crosses the auto threshold LATER than before (fewer wasted
// summarizer calls), while a dense set still trips it.
func TestCountThresholdEngagement(t *testing.T) {
	c := New(Config{ContextWindow: 200_000, MaxOutputTokens: 8_000}, nil)
	prose := benchConv(50, 3)

	legacyProse := legacyEstimate(llm.MessagesForAPI(prose))
	if got := c.count(prose, 0); got >= legacyProse {
		t.Errorf("prose count=%d above legacy=%d — compaction would still engage early", got, legacyProse)
	}

	// A dense working set sized to trip the auto threshold under legacy
	// pricing (chars/3) must not fall below either the threshold or the
	// legacy gate count — dense content never engages compaction later.
	blob := strings.Repeat("Ab3dEf7hJk9mNp1qRs4tUv6wXy0Bc2dEf", 16) // 528 bytes
	n := (c.autoThreshold()*3)/len(blob) + 1
	dense := []llm.Message{llm.UserText(strings.Repeat(blob, n))}
	got, legacy := c.count(dense, 0), legacyEstimate(llm.MessagesForAPI(dense))
	if got < c.autoThreshold() {
		t.Errorf("dense count=%d below auto threshold=%d", got, c.autoThreshold())
	}
	if got < legacy {
		t.Errorf("dense count=%d below legacy=%d — threshold engagement regressed", got, legacy)
	}
}

// Small tool_use inputs stay prose-priced (region below denseRegionMin): a few
// tokens of slack there is harmless, and pricing tiny JSON dense would skew
// short transcripts the other way.
func TestEstimateTokensSmallInputStaysProse(t *testing.T) {
	msgs := []llm.Message{llm.UserText("aaaa")} // 4/4
	if got := EstimateTokens(msgs); got != 1 {
		t.Errorf("EstimateTokens=%d, want 1", got)
	}
	if got := EstimateTokens(nil); got != 0 {
		t.Errorf("EstimateTokens(nil)=%d, want 0", got)
	}
	if got := EstimateTokens([]llm.Message{{Role: llm.RoleUser}}); got != 0 {
		t.Errorf("EstimateTokens(empty content)=%d, want 0", got)
	}
}
