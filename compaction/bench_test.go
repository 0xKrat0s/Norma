package compaction

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

// benchConv builds a realistic agent conversation: nTurns user/assistant text
// exchanges with a Read tool result after every toolEvery turns.
func benchConv(nTurns, toolEvery int) []llm.Message {
	msgs := make([]llm.Message, 0, nTurns*3)
	for i := 0; i < nTurns; i++ {
		msgs = append(msgs, llm.UserText(fmt.Sprintf(
			"Turn %d: investigate the failing test and suggest a fix. Context: the harness schedules tool calls concurrently.", i)))
		if i%toolEvery == toolEvery-1 {
			id := fmt.Sprintf("toolu_%04d", i)
			msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{
				Type:  llm.BlockToolUse,
				ID:    id,
				Name:  "Read",
				Input: []byte(fmt.Sprintf(`{"file_path":"harness/file_%d.go"}`, i)),
			}}})
			msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{
				llm.ToolResultText(id, fmt.Sprintf("func Handler%d() {\n%s}\n", i,
					strings.Repeat("\tstep in the tool output body\n", 60)), false),
			}})
		}
		msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
			llm.TextBlock(fmt.Sprintf("The test fails because of reason %d; here is a paragraph of analysis and a proposed patch.", i)),
		}})
	}
	return msgs
}

func BenchmarkEstimateTokens(b *testing.B) {
	msgs := benchConv(100, 3)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := EstimateTokens(msgs); got <= 0 {
			b.Fatalf("EstimateTokens = %d", got)
		}
	}
}

// BenchmarkEstimateTokensDense prices a base64/minified-JSON-heavy conversation
// through the same estimator; classification must not fall back to per-byte
// regexp scans (zero allocs expected).
func BenchmarkEstimateTokensDense(b *testing.B) {
	blob := strings.Repeat("Ab3dEf7hJk9mNp1qRs4tUv6wXy0Bc2dEf", 12) // 408 bytes
	msg := llm.UserText(`{"results":[` + strings.Repeat(`{"id":1,"hash":"`+blob+`","ok":true},`, 12) + `]}`)
	msgs := []llm.Message{msg}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := EstimateTokens(msgs); got <= 0 {
			b.Fatalf("EstimateTokens = %d", got)
		}
	}
}

func BenchmarkPreNoop(b *testing.B) {
	// Comfortably under every threshold: Pre should just count tokens and
	// return the conversation unchanged.
	c := New(Config{ContextWindow: 200_000, MaxOutputTokens: 8_000, KeepRecent: 8}, nil)
	msgs := benchConv(40, 4)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if out := c.Pre(ctx, msgs, 0); len(out) != len(msgs) {
			b.Fatalf("Pre changed a small conversation: %d -> %d", len(msgs), len(out))
		}
	}
}

func BenchmarkPreAutoCompact(b *testing.B) {
	// Tiny window: every call lands above the auto threshold and runs the full
	// MicroCompact + AutoCompact pipeline against a stub summarizer.
	c := New(Config{ContextWindow: 6_000, MaxOutputTokens: 1_000, KeepRecent: 2},
		func(ctx context.Context, msgs []llm.Message) (string, error) {
			return "Summary of the earlier conversation.", nil
		})
	msgs := benchConv(40, 2)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := c.Pre(ctx, msgs, 0)
		if c.count(out, 0) >= c.count(msgs, 0) {
			b.Fatalf("AutoCompact did not shrink the token footprint: %d -> %d tokens",
				c.count(msgs, 0), c.count(out, 0))
		}
	}
}

func BenchmarkMicroCompact(b *testing.B) {
	c := New(Config{ContextWindow: 200_000, MaxOutputTokens: 8_000, KeepRecent: 8}, nil)
	// 30 Read results, only the most recent 5 survive: exercises the id scan,
	// the keep-recent window, and the clearing rewrite.
	msgs := benchConv(45, 1)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, changed := c.microCompact(msgs)
		if !changed {
			b.Fatal("microCompact reported no change")
		}
		if len(out) != len(msgs) {
			b.Fatalf("microCompact changed message count: %d -> %d", len(msgs), len(out))
		}
	}
}
