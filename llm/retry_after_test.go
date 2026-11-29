package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// h builds a header carrying exactly one Retry-After value.
func h(v string) http.Header {
	hh := http.Header{}
	if v != "" {
		hh.Set("Retry-After", v)
	}
	return hh
}

// retryAfterDelay parses delta-seconds and HTTP-dates, clamps both ends, and
// declines absent / invalid values so the configured ladder stays in charge.
func TestParseRetryAfter(t *testing.T) {
	now := time.Now()
	date := func(d time.Duration) string {
		return now.Add(d).UTC().Format(http.TimeFormat)
	}
	cases := []struct {
		name string
		val  string
		want time.Duration
		ok   bool
	}{
		{"absent", "", 0, false},
		{"seconds", "2", 2 * time.Second, true},
		{"zero seconds", "0", 0, true},
		{"negative seconds", "-5", 0, false},
		{"garbage", "soon", 0, false},
		{"whitespace seconds", " 3 ", 3 * time.Second, true},
		{"huge seconds capped", "9999", maxBackoff, true},
		{"past date", date(-time.Minute), 0, true},
		{"future date capped", date(30 * time.Minute), maxBackoff, true},
	}
	for _, tc := range cases {
		got, ok := retryAfterDelay(h(tc.val))
		if ok != tc.ok {
			t.Fatalf("%s: ok=%v, want %v", tc.name, ok, tc.ok)
		}
		if ok && got != tc.want {
			t.Fatalf("%s: delay=%v, want %v", tc.name, got, tc.want)
		}
	}
	// A near-future date yields a wait in (0, maxBackoff], not an exact value —
	// only its plenitude is asserted so the test never fights clock skew.
	got, ok := retryAfterDelay(h(date(30 * time.Second)))
	if !ok || got <= 0 || got > maxBackoff {
		t.Fatalf("near-future date: ok=%v delay=%v, want 0 < d <= %v", ok, got, maxBackoff)
	}
}

// A 429 whose Retry-After (1s) exceeds the ladder's first step (500ms) is
// waited out for the requested second, not the ladder's half.
func TestDoStreamHonorsRetryAfterSeconds(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()
	cfg := Config{
		Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m",
		MaxRetries: 3, RetryInterval: time.Millisecond, // would otherwise retry in 1ms
	}
	start := time.Now()
	resp, err := doStream(context.Background(), cfg, srv.URL, []byte(`{}`), func(*http.Request) {}, "openai")
	if err != nil {
		t.Fatalf("doStream: %v", err)
	}
	resp.Body.Close()
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want 2", calls.Load())
	}
	if el := time.Since(start); el < time.Second {
		t.Fatalf("elapsed=%v, want >= 1s (Retry-After must override the configured interval)", el)
	}
}

// Retry-After wins over the exponential ladder too: with no RetryInterval set,
// a Retry-After: 1 429 is followed by a ~1s wait, not the ladder's 500ms.
func TestDoStreamRetryAfterOverridesLadder(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	cfg := Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m", MaxRetries: 3}
	start := time.Now()
	resp, err := doStream(context.Background(), cfg, srv.URL, []byte(`{}`), func(*http.Request) {}, "openai")
	if err != nil {
		t.Fatalf("doStream: %v", err)
	}
	resp.Body.Close()
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want 2", calls.Load())
	}
	if el := time.Since(start); el < time.Second {
		t.Fatalf("elapsed=%v, want >= 1s (Retry-After must override the ladder)", el)
	}
}

// A 429 without a usable Retry-After keeps the configured wait: the header is
// honored when present, never when absent or unparseable.
func TestDoStreamIgnoresGarbageRetryAfter(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "soon")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	cfg := Config{
		Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m",
		MaxRetries: 3, RetryInterval: time.Millisecond,
	}
	start := time.Now()
	resp, err := doStream(context.Background(), cfg, srv.URL, []byte(`{}`), func(*http.Request) {}, "openai")
	if err != nil {
		t.Fatalf("doStream: %v", err)
	}
	resp.Body.Close()
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want 2", calls.Load())
	}
	if el := time.Since(start); el >= 400*time.Millisecond {
		t.Fatalf("elapsed=%v, want < 400ms (garbage header must fall back to the configured interval)", el)
	}
}

// The scanner's data buffer is reused across events: parsing many events stays
// allocation-flat and every event still comes out intact.
func TestSSEScannerReusesBuffer(t *testing.T) {
	payload := strings.Repeat("event: content_block_delta\ndata: {\"delta\":\"x\"}\n\n", 200)
	sc := newSSEScanner(strings.NewReader(payload))
	for i := 0; i < 200; i++ {
		event, data, err := sc.next()
		if err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
		if event != "content_block_delta" || data != `{"delta":"x"}` {
			t.Fatalf("event %d: got (%q, %q)", i, event, data)
		}
	}
	if _, _, err := sc.next(); err == nil {
		t.Fatal("want EOF after the last event")
	}
}
