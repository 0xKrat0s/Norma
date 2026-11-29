package tool

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// With KeepAlive unset, a dialer behaves exactly as before, on both transport
// shapes: keep-alive disabled and no pooling overrides (the dialer-only clone
// keeps DefaultTransport's MaxIdleConnsPerHost/IdleConnTimeout; the proxy/TLS
// transport keeps its zero values).
func TestWebFetchKeepAliveDefaultUnchanged(t *testing.T) {
	// Dialer-only path: clone of DefaultTransport.
	tr, ok := newFetchClient(WebFetchConfig{DialContext: (&dialRecorder{}).dial}).Transport.(*http.Transport)
	if !ok {
		t.Fatalf("dialer-only: want *http.Transport, got %T", tr)
	}
	if !tr.DisableKeepAlives {
		t.Error("dialer-only default: DisableKeepAlives is false, want true")
	}
	def := http.DefaultTransport.(*http.Transport)
	if tr.MaxIdleConnsPerHost != def.MaxIdleConnsPerHost {
		t.Errorf("dialer-only default: MaxIdleConnsPerHost = %d, want DefaultTransport's %d", tr.MaxIdleConnsPerHost, def.MaxIdleConnsPerHost)
	}
	if tr.IdleConnTimeout != def.IdleConnTimeout {
		t.Errorf("dialer-only default: IdleConnTimeout = %v, want DefaultTransport's %v", tr.IdleConnTimeout, def.IdleConnTimeout)
	}

	// Proxy / TLS path with a dialer.
	tr, ok = newFetchClient(WebFetchConfig{Proxy: deadProxy, DialContext: (&dialRecorder{}).dial}).Transport.(*http.Transport)
	if !ok {
		t.Fatalf("proxy path: want *http.Transport, got %T", tr)
	}
	if !tr.DisableKeepAlives {
		t.Error("proxy path default: DisableKeepAlives is false, want true")
	}
	if tr.MaxIdleConnsPerHost != 0 || tr.IdleConnTimeout != 0 {
		t.Errorf("proxy path default: pooling set (MaxIdleConnsPerHost=%d, IdleConnTimeout=%v), want zero values", tr.MaxIdleConnsPerHost, tr.IdleConnTimeout)
	}

	// End to end: two sequential fetches still dial twice through the same client.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	d := &dialRecorder{}
	res := fetchURL(t, context.Background(), WebFetchConfig{DialContext: d.dial}, srv.URL)
	if res.IsError {
		t.Fatalf("default fetch failed: %q", res.Flatten())
	}
	res = fetchURL(t, context.Background(), WebFetchConfig{DialContext: d.dial}, srv.URL)
	if res.IsError {
		t.Fatalf("default fetch failed: %q", res.Flatten())
	}
	if got, want := d.snapshot(), map[string]int{srvAddr(srv): 2}; !sameCounts(got, want) {
		t.Fatalf("default dials = %v, want %v (no reuse without KeepAlive)", got, want)
	}
}

// KeepAlive with a dialer: sequential fetches to one host reuse a single
// connection (one dial), through the primary client — on the dialer-only
// transport and on the InsecureTLS transport — and pooling is applied.
func TestWebFetchKeepAliveReusesConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "text/html")
		w.Write([]byte(`<html><body><h1>reused</h1></body></html>`))
	}))
	defer srv.Close()

	for _, insecure := range []bool{false, true} {
		d := &dialRecorder{}
		cfg := WebFetchConfig{DialContext: d.dial, KeepAlive: true, InsecureTLS: insecure}
		c := newFetchClient(cfg)
		tr := c.Transport.(*http.Transport)
		if tr.DisableKeepAlives {
			t.Errorf("insecure=%v: DisableKeepAlives is true with KeepAlive", insecure)
		}
		if tr.MaxIdleConnsPerHost != keepAliveMaxIdlePerHost {
			t.Errorf("insecure=%v: MaxIdleConnsPerHost = %d, want %d", insecure, tr.MaxIdleConnsPerHost, keepAliveMaxIdlePerHost)
		}
		if tr.IdleConnTimeout != keepAliveIdleTimeout {
			t.Errorf("insecure=%v: IdleConnTimeout = %v, want %v", insecure, tr.IdleConnTimeout, keepAliveIdleTimeout)
		}
		for i := 0; i < 3; i++ {
			resp, err := c.Get(srv.URL)
			if err != nil {
				t.Fatalf("insecure=%v fetch %d: %v", insecure, i+1, err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		if got, want := d.snapshot(), map[string]int{srvAddr(srv): 1}; !sameCounts(got, want) {
			t.Fatalf("insecure=%v: dials = %v, want %v (one reused connection)", insecure, got, want)
		}
	}
}

// KeepAlive is end-to-end: one WebFetch tool instance (one shared client and
// pool) dials once for two sequential fetches of the same host, and the fetched
// content is intact.
func TestWebFetchKeepAliveToolFetches(t *testing.T) {
	var hits counter
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.inc()
		w.Header().Set("content-type", "text/html")
		w.Write([]byte(`<html><body><p>keep-alive page</p></body></html>`))
	}))
	defer srv.Close()
	d := &dialRecorder{}
	wf := NewWebFetch(WebFetchConfig{DialContext: d.dial, KeepAlive: true})
	raw, _ := json.Marshal(map[string]any{"url": srv.URL})
	for i := 0; i < 2; i++ {
		res, err := wf.Call(context.Background(), raw, &ToolContext{})
		if err != nil {
			t.Fatalf("fetch %d: %v", i+1, err)
		}
		if res.IsError || !strings.Contains(res.Flatten(), "keep-alive page") {
			t.Fatalf("fetch %d failed: %q", i+1, res.Flatten())
		}
	}
	if got, want := d.snapshot(), map[string]int{srvAddr(srv): 1}; !sameCounts(got, want) {
		t.Fatalf("tool dials = %v, want %v", got, want)
	}
	if hits.get() != 2 {
		t.Fatalf("server hits = %d, want 2", hits.get())
	}
}

// KeepAlive carries into the proxy-path transport and the direct (no-proxy)
// retry client; without a dialer it changes nothing.
func TestWebFetchKeepAliveTransports(t *testing.T) {
	// Proxy + dialer + KeepAlive: keep-alives on, pooling applied.
	tr, ok := newFetchClient(WebFetchConfig{Proxy: deadProxy, DialContext: (&dialRecorder{}).dial, KeepAlive: true}).Transport.(*http.Transport)
	if !ok {
		t.Fatalf("proxy path: want *http.Transport, got %T", tr)
	}
	if tr.DisableKeepAlives {
		t.Error("proxy path: DisableKeepAlives is true with KeepAlive")
	}
	if tr.MaxIdleConnsPerHost != keepAliveMaxIdlePerHost || tr.IdleConnTimeout != keepAliveIdleTimeout {
		t.Errorf("proxy path pooling = (%d, %v), want (%d, %v)", tr.MaxIdleConnsPerHost, tr.IdleConnTimeout, keepAliveMaxIdlePerHost, keepAliveIdleTimeout)
	}

	// The direct retry client keeps the same setting.
	dtr, ok := newDirectClient(WebFetchConfig{Proxy: deadProxy, DialContext: (&dialRecorder{}).dial, KeepAlive: true}).Transport.(*http.Transport)
	if !ok {
		t.Fatalf("direct client: want *http.Transport, got %T", dtr)
	}
	if dtr.DisableKeepAlives {
		t.Error("direct client: DisableKeepAlives is true with KeepAlive")
	}
	if dtr.MaxIdleConnsPerHost != keepAliveMaxIdlePerHost {
		t.Errorf("direct client: MaxIdleConnsPerHost = %d, want %d", dtr.MaxIdleConnsPerHost, keepAliveMaxIdlePerHost)
	}

	// Without a dialer KeepAlive is a no-op: the default client stays default.
	if c := newFetchClient(WebFetchConfig{KeepAlive: true}); c.Transport != nil {
		t.Fatalf("KeepAlive without dialer must keep the default transport, got %T", c.Transport)
	}

	// Behavioral: two fetches through one tool instance via a live proxy dial it
	// once when KeepAlive is set (the proxy must not send "Connection: close").
	poxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := r.Clone(r.Context())
		out.RequestURI = ""
		resp, err := (&http.Transport{}).RoundTrip(out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	defer poxy.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("via proxy"))
	}))
	defer srv.Close()
	d := &dialRecorder{}
	wf := NewWebFetch(WebFetchConfig{Proxy: poxy.URL, DialContext: d.dial, KeepAlive: true})
	raw, _ := json.Marshal(map[string]any{"url": srv.URL})
	for i := 0; i < 2; i++ {
		res, err := wf.Call(context.Background(), raw, &ToolContext{})
		if err != nil {
			t.Fatalf("proxied fetch %d: %v", i+1, err)
		}
		if res.IsError || !strings.Contains(res.Flatten(), "via proxy") {
			t.Fatalf("proxied fetch %d failed: %q", i+1, res.Flatten())
		}
	}
	if got, want := d.snapshot(), map[string]int{srvAddr(poxy): 1}; !sameCounts(got, want) {
		t.Fatalf("proxied dials = %v, want %v (one reused proxy connection)", got, want)
	}
}

// Benchmark: 30 sequential fetches of one host through a pinned dialer,
// default (fresh connection per fetch) vs KeepAlive (one reused connection).
// Run: go test ./tool -run '^$' -bench BenchmarkWebFetchKeepAlive -benchtime 3x
func benchmarkFetchN(b *testing.B, cfg WebFetchConfig) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "text/html")
		w.Write([]byte(`<html><body><p>benchmark page</p></body></html>`))
	}))
	defer srv.Close()
	cfg.DialContext = (&dialRecorder{}).dial
	c := newFetchClient(cfg)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for j := 0; j < 30; j++ {
			resp, err := c.Get(srv.URL)
			if err != nil {
				b.Fatalf("fetch: %v", err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}
}

func BenchmarkWebFetchKeepAliveOff(b *testing.B) { benchmarkFetchN(b, WebFetchConfig{}) }
func BenchmarkWebFetchKeepAliveOn(b *testing.B)  { benchmarkFetchN(b, WebFetchConfig{KeepAlive: true}) }
