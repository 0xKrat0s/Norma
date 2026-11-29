package llm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// doStream sends the streaming request with retries on transient failures and
// returns a 200 response (caller reads + closes the body). Only the request
// establishment phase is retried — connection reset / timeout / 429 / 5xx before
// any stream data is consumed — so retrying is safe (it can't duplicate
// partially-streamed assistant output). A mid-stream drop is the caller's to
// surface. Context cancellation is never retried and interrupts the backoff.
// Count comes from cfg.retries(), the wait between attempts from
// cfg.retryDelay() (exponential by default, fixed when Config.RetryInterval is
// set) — unless the failing response carries a parseable Retry-After header
// (429/5xx senders do), which is honored in its place (see retryAfterDelay).
func doStream(ctx context.Context, cfg Config, url string, body []byte, setHeaders func(*http.Request), errPrefix string) (*http.Response, error) {
	// Rate limit once per logical request (outside the retry loop, so retries do
	// not consume additional tokens). Shared across all callers of this provider.
	if err := cfg.limiter.Wait(ctx); err != nil {
		return nil, err
	}
	// NewProvider always sets HTTPClient; a hand-built Config (tests, embedded
	// callers) gets the default client rather than a nil-pointer panic.
	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	retries := cfg.retries()
	// Defensive default: NewProvider wires cfg.HTTPClient, but doStream is also
	// called with bare Configs (tests, retry probing). A nil client would
	// panic inside net/http; fall back to the standard client instead.
	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		setHeaders(req)

		resp, err := client.Do(req)
		if err == nil && resp.StatusCode == http.StatusOK {
			return resp, nil
		}

		retryable := false
		switch {
		case err != nil:
			retryable = ctx.Err() == nil // transient network error (not cancellation)
		case isRetryableStatus(resp.StatusCode):
			retryable = true
		}
		if attempt >= retries || !retryable {
			if err != nil {
				return nil, err
			}
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return nil, fmt.Errorf("%s: status %d: %s", errPrefix, resp.StatusCode, strings.TrimSpace(string(data)))
		}
		if resp != nil {
			resp.Body.Close()
		}
		delay := cfg.retryDelay(attempt)
		if resp != nil {
			if d, ok := retryAfterDelay(resp.Header); ok {
				delay = d
			}
		}
		if !backoffSleep(ctx, delay) {
			return nil, ctx.Err() // context cancelled during backoff
		}
	}
}

func isRetryableStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout, // 408
		http.StatusTooManyRequests,     // 429
		http.StatusInternalServerError, // 500
		http.StatusBadGateway,          // 502
		http.StatusServiceUnavailable,  // 503
		http.StatusGatewayTimeout:      // 504
		return true
	}
	return false
}

// maxBackoff caps a single wait, whether it comes from the exponential ladder
// or from a server-sent Retry-After header.
const maxBackoff = 8 * time.Second

// expBackoff is the default retry ladder: 0.5s, 1s, 2s, … capped at 8s. Used
// whenever the caller did not pin a fixed interval on the Config.
func expBackoff(attempt int) time.Duration {
	d := 500 * time.Millisecond * (1 << attempt)
	if d > maxBackoff {
		d = maxBackoff
	}
	return d
}

// retryAfterDelay extracts the wait a Retry-After header asks for (RFC 9110
// allows delta-seconds or an HTTP-date; Anthropic and OpenAI send seconds on
// 429). The value is clamped to [0, maxBackoff]: an earlier date means "retry
// now", and a later one cannot stall the caller longer than the ladder's own
// cap. ok is false when the header is absent or unparseable, leaving the
// configured retryDelay in charge.
func retryAfterDelay(h http.Header) (time.Duration, bool) {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n < 0 {
			return 0, false // invalid per RFC 9110
		}
		return min(time.Duration(n)*time.Second, maxBackoff), true
	}
	if t, err := http.ParseTime(v); err == nil {
		d := time.Until(t)
		if d < 0 {
			d = 0
		}
		return min(d, maxBackoff), true
	}
	return 0, false
}

// backoffSleep waits d, interruptible by ctx. Returns false if the context was
// cancelled (or d is non-positive, which never happens for a real wait).
func backoffSleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
