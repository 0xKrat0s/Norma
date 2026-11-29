package llm

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

// benchSSEStream builds a synthetic Anthropic-style SSE body with n events.
func benchSSEStream(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		switch i % 3 {
		case 0:
			fmt.Fprintf(&b, "event: content_block_delta\ndata: {\"type\":\"text_delta\",\"text\":\"chunk %d of the streamed response body\"}\n\n", i)
		case 1:
			fmt.Fprintf(&b, ": keep-alive comment\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n")
		default:
			fmt.Fprintf(&b, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
		}
	}
	return b.String()
}

func BenchmarkSSEScanner(b *testing.B) {
	body := benchSSEStream(500)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := newSSEScanner(strings.NewReader(body))
		events := 0
		for {
			_, _, err := s.next()
			if err == io.EOF {
				break
			}
			if err != nil {
				b.Fatal(err)
			}
			events++
		}
		if events != 500 {
			b.Fatalf("parsed %d events, want 500", events)
		}
	}
}

// benchHistory builds a conversation with nText text turns and tool exchanges
// (one tool_use message + one tool_result message) after every toolEvery-th
// turn. Total message count is roughly nText * (1 + 1/toolEvery).
func benchHistory(nText, toolEvery int) []Message {
	msgs := make([]Message, 0, nText*2)
	toolN := 0
	for i := 0; i < nText; i++ {
		msgs = append(msgs, UserText(fmt.Sprintf(
			"User turn %d: please look into the %s aspect of the problem and report back with details.",
			i, []string{"latency", "memory", "correctness", " ergonomics"}[i%4])))
		if i%toolEvery == toolEvery-1 {
			toolN++
			id := fmt.Sprintf("toolu_%04d", toolN)
			msgs = append(msgs, Message{Role: RoleAssistant, Content: []ContentBlock{{
				Type:  BlockToolUse,
				ID:    id,
				Name:  "Read",
				Input: []byte(fmt.Sprintf(`{"file_path":"src/pkg/file_%d.go","limit":200}`, i)),
			}}})
			msgs = append(msgs, Message{Role: RoleUser, Content: []ContentBlock{
				ToolResultText(id, fmt.Sprintf(
					"contents of file_%d.go: package pkg\n\nfunc Handler%d(w io.Writer, r *request) error {\n\t// ...%s\n}\n",
					i, i, strings.Repeat(" line of implementation detail\n", 40)), false),
			}})
		}
		msgs = append(msgs, Message{Role: RoleAssistant, Content: []ContentBlock{
			TextBlock(fmt.Sprintf("Assistant turn %d: analysis of the requested aspect with a moderately long paragraph of reasoning.", i)),
		}})
	}
	return msgs
}

func benchToolHistory() []Message { return benchHistory(200, 3) }

func BenchmarkPairToolBlocks(b *testing.B) {
	msgs := benchToolHistory()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := PairToolBlocks(msgs)
		if len(out) != len(msgs) {
			b.Fatalf("well-formed history changed: %d -> %d messages", len(msgs), len(out))
		}
	}
}

func BenchmarkLastBoundaryIndex(b *testing.B) {
	msgs := benchToolHistory()
	msgs = append(msgs, BoundaryMessage(BoundaryMeta{Trigger: "auto", PreTokens: 150000}))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := LastBoundaryIndex(msgs); got != len(msgs)-1 {
			b.Fatalf("LastBoundaryIndex = %d, want %d", got, len(msgs)-1)
		}
	}
}

func BenchmarkMessagesForAPI(b *testing.B) {
	msgs := benchToolHistory()
	// Boundary a third of the way in: the pre-boundary history is retained in
	// the array but must not reach the API view.
	cut := len(msgs) / 3
	withBoundary := make([]Message, 0, len(msgs)+1)
	withBoundary = append(withBoundary, msgs[:cut]...)
	withBoundary = append(withBoundary, BoundaryMessage(BoundaryMeta{Trigger: "auto", PreTokens: 90000, MessagesSummarized: cut}))
	withBoundary = append(withBoundary, msgs[cut:]...)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := MessagesForAPI(withBoundary)
		if len(out) >= len(withBoundary) {
			b.Fatalf("API view not smaller than history: %d vs %d", len(out), len(withBoundary))
		}
	}
}

func BenchmarkBoundaryMetaRoundTrip(b *testing.B) {
	meta := BoundaryMeta{
		Trigger:            "auto",
		PreTokens:          142_311,
		MessagesSummarized: 87,
		ActiveSkills:       []string{"systematic-debugging", "verification-before-completion"},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, ok := ParseBoundaryMeta(BoundaryMessage(meta))
		if !ok || got.Trigger != meta.Trigger || got.PreTokens != meta.PreTokens ||
			got.MessagesSummarized != meta.MessagesSummarized ||
			strings.Join(got.ActiveSkills, ",") != strings.Join(meta.ActiveSkills, ",") {
			b.Fatalf("round trip mismatch: %+v (ok=%v)", got, ok)
		}
	}
}
