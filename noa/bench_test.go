package noa

import (
	"fmt"
	"strings"
	"testing"
)

// benchText is a mixed ASCII/CJK body approximating real conversation content.
func benchText(n int) string {
	ascii := "The scheduled tool call returned %d rows before the compaction window closed; retrying with a narrower range. "
	cjk := "压缩上下文时保留最近的工具结果，避免破坏正在进行的任务。"
	var b strings.Builder
	for i := 0; i < n; i++ {
		if i%5 == 4 {
			b.WriteString(cjk)
		} else {
			fmt.Fprintf(&b, ascii, i)
		}
	}
	return b.String()
}

func BenchmarkDefaultCountTokens(b *testing.B) {
	text := benchText(40) // ~2.6 KB
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := DefaultCountTokens(text); got == 0 {
			b.Fatal("DefaultCountTokens returned 0")
		}
	}
}

func BenchmarkEstimateTokensFast(b *testing.B) {
	text := benchText(40)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := EstimateTokensFast(text); got == 0 {
			b.Fatal("EstimateTokensFast returned 0")
		}
	}
}

func BenchmarkParseBoundary(b *testing.B) {
	refs := []string{"m00042", "b17", "m1"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := ParseBoundary(refs[i%len(refs)]); !ok {
			b.Fatalf("ParseBoundary(%q) failed", refs[i%len(refs)])
		}
	}
}

// benchTruncateMsgs builds a conversation with nTool large tool results padded
// by small text turns.
func benchTruncateMsgs(nTool int) []CoreMessage {
	msgs := make([]CoreMessage, 0, nTool*2)
	for i := 0; i < nTool; i++ {
		msgs = append(msgs, CoreMessage{ID: fmt.Sprintf("m%05d", i+1), Role: RoleUser, ContentType: CTText,
			Text: fmt.Sprintf("user turn %d asking about the current state", i)})
		msgs = append(msgs, CoreMessage{ID: fmt.Sprintf("m%05d", nTool+i+1), Role: RoleUser, ContentType: CTToolResult,
			ToolName: "Bash", ToolCallID: fmt.Sprintf("call_%04d", i),
			Text: fmt.Sprintf("exit 0\n%s", strings.Repeat("stdout line from a long-running command\n", 200))})
	}
	return msgs
}

func BenchmarkTruncateLargeToolOutputs(b *testing.B) {
	cfg := DefaultConfig(30_000) // threshold at 95% => 28,500 tokens
	msgs := benchTruncateMsgs(60)
	// Well past the threshold so the truncation pass always runs.
	total := 29_000
	for _, m := range msgs {
		total += DefaultCountTokens(m.Text)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := TruncateLargeToolOutputs(msgs, total, cfg, DefaultCountTokens)
		if res.TruncatedCount == 0 {
			b.Fatal("TruncateLargeToolOutputs truncated nothing")
		}
	}
}
