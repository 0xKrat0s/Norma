package llm

import (
	"strings"
	"testing"
)

// BenchmarkSSEScanner measures the cost of draining a 1000-event stream. The
// 64KB bufio buffer is a fixed per-scanner cost; the per-event allocation
// profile is what changes with buffer reuse.
func BenchmarkSSEScanner(b *testing.B) {
	events := strings.Repeat("event: message\ndata: {\"delta\":\"hello\"}\n\n", 1000)
	b.ReportAllocs()
	b.SetBytes(int64(len(events)))
	for i := 0; i < b.N; i++ {
		sc := newSSEScanner(strings.NewReader(events))
		for {
			_, _, err := sc.next()
			if err != nil {
				break
			}
		}
	}
}
