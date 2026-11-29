package memory

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// benchStore seeds a store with n memories in a temp dir once, so the benchmark
// measures Relevant's scan+score+rank path, not file creation.
func benchStore(b *testing.B, n int) *Store {
	b.Helper()
	s := NewStore(b.TempDir())
	now := time.Now()
	for i := 0; i < n; i++ {
		topics := []string{"go debugging", "deploy pipeline", "user preferences", "api rate limits", "test strategy"}
		m := Memory{
			Name:        fmt.Sprintf("memory-%02d", i),
			Description: fmt.Sprintf("Notes about %s", topics[i%len(topics)]),
			Type:        typeFor(i),
			Content: fmt.Sprintf("Detailed guidance on %s. Includes commands, gotchas, and the %s workflow used in this repository.",
				topics[i%len(topics)], topics[(i+1)%len(topics)]) + strings.Repeat(" Additional context line.\n", 20),
			ModTime: now.Add(-time.Duration(i) * time.Hour),
		}
		if err := s.Save(m); err != nil {
			b.Fatal(err)
		}
	}
	return s
}

func typeFor(i int) Type {
	if i%2 == 0 {
		return TypeProject
	}
	return TypeFeedback
}

func BenchmarkStoreRelevant(b *testing.B) {
	s := benchStore(b, 40)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		got := s.Relevant("how does the deploy pipeline handle rate limits", 5)
		if len(got) == 0 {
			b.Fatal("Relevant returned nothing")
		}
	}
}

func BenchmarkRenderForInjection(b *testing.B) {
	s := benchStore(b, 40)
	mems, err := s.Scan()
	if err != nil {
		b.Fatal(err)
	}
	if len(mems) != 40 {
		b.Fatalf("scanned %d memories, want 40", len(mems))
	}
	now := time.Now()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := RenderForInjection(mems, now)
		if len(out) == 0 {
			b.Fatal("RenderForInjection returned empty text")
		}
	}
}
