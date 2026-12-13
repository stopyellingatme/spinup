package main

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// stallHandler stops the whole server for one stall after every `every` requests. The mutex
// makes the stall global, as a garbage collection pause or a lock does.
type stallHandler struct {
	mu    sync.Mutex
	n     int
	every int
	stall time.Duration
}

func (h *stallHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	h.mu.Lock()
	h.n++
	if h.n%h.every == 0 {
		time.Sleep(h.stall)
	}
	h.mu.Unlock()
	_, _ = w.Write([]byte("ok"))
}

func histOf(t *testing.T, j HistJSON) *Histogram {
	t.Helper()
	h, err := HistogramFromJSON(j)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestOpenLoopCorrectsStall proves the correction. The stub stops for 2 seconds after every
// 1,000 requests. One worker sends the requests, so the uncorrected service time shows only
// the 1 stalled request in 1,000. The requests that are due during the stall wait, and the
// corrected latency shows their wait. The rate of 200 req/s leaves the one worker a lot of spare
// time, also on a slow CI runner with the race detector, so the backlog after a stall drains fast
// and the corrected tail stays near the stall time.
//
// The stall is 2 times capHold. The overload flag needs the pool at its cap for capHold, and the
// dispatcher sees the cap some milliseconds after the stall starts. A stall of exactly capHold
// made the flag depend on the timing of the runner (issue #124).
func TestOpenLoopCorrectsStall(t *testing.T) {
	if testing.Short() {
		t.Skip("the stall test runs 12 seconds")
	}
	srv := startTestServer(t, &stallHandler{every: 1000, stall: 2 * capHold})
	defer srv.Close()

	res := Run(context.Background(), Config{URL: srv.URL, Rate: 200, Duration: 10 * time.Second,
		PoolStart: 1, PoolMax: 1, KeepGoing: true, Expect: http.StatusOK, Timeout: 20 * time.Second})
	if res.Errors != 0 || res.Mode != "open" || res.Samples < 1900 {
		t.Fatalf("result = %+v, want an open-loop run with 1,900 samples or more and no errors", res)
	}
	corrected := float64(histOf(t, res.Histogram).Quantile(0.999)) / 1e6
	uncorrected := float64(histOf(t, res.ServiceHistogram).Quantile(0.999)) / 1e6
	t.Logf("samples %d, corrected p99.9 %.1f ms, uncorrected p99.9 %.1f ms, achieved %.0f req/s",
		res.Samples, corrected, uncorrected, res.AchievedRate)
	if corrected < 1600 || corrected > 3000 {
		t.Errorf("the corrected p99.9 is %.1f ms, want near 2000 ms", corrected)
	}
	// The limit is a quarter of the lowest corrected value. It keeps the two
	// measures apart, and it lets a slow CI runner with the race detector pass
	// (the macOS runner gave 175 ms once).
	if uncorrected > 400 {
		t.Errorf("the uncorrected p99.9 is %.1f ms, want a value far below the corrected one (under 400 ms)", uncorrected)
	}
	// Fewer than 10,000 samples: the JSON does not print p99.9.
	if res.P999Reliable || res.Latency.P999 != 0 || res.Service.P999 != 0 || res.TTFB.P999 != 0 || res.Jitter.P999 != 0 {
		t.Errorf("p999 = %v and %v (ttfb and lag too) with %d samples, want 0 (the limit is %d samples)", res.Latency.P999, res.Service.P999, res.Samples, minP999Samples)
	}
	if res.Latency.P99 < 100 {
		t.Errorf("the corrected p99 is %.1f ms, want a wait of the stalled requests", res.Latency.P99)
	}
	// One worker at the cap with waiting requests sets the flag, and -keep-going does not stop the run.
	if !res.Overload {
		t.Errorf("overload = false, want true (the pool is at its cap and requests wait)")
	}
}

func TestDispatcherThroughput(t *testing.T) {
	if testing.Short() {
		t.Skip("the throughput test runs 2 seconds")
	}
	if raceEnabled {
		t.Skip("the race detector slows the dispatcher, so the timing limits do not apply. Run go test without -race")
	}
	// A fast stub: the sender returns at once, so the test measures the dispatcher alone.
	factory := func(context.Context) sender {
		return func(int64) outcome { return outcome{code: http.StatusOK, ttfb: time.Microsecond} }
	}
	res := execute(context.Background(), Config{URL: "http://stub/", Rate: 60000, Duration: 1500 * time.Millisecond,
		PoolStart: 64, PoolMax: 512, KeepGoing: true, Expect: http.StatusOK, Timeout: time.Second}.withDefaults(), factory, &connStats{})
	t.Logf("scheduled %d, samples %d, achieved %.0f req/s, lag p50 %.3f p99 %.3f max %.3f ms, in flight %d",
		res.Scheduled, res.Samples, res.AchievedRate, res.Jitter.P50, res.Jitter.P99, res.Jitter.Max, res.MaxInFlight)
	if res.Scheduled != 90000 || res.Samples != 90000 {
		t.Errorf("scheduled %d and samples %d, want 90000 for 60000 req/s and 1.5 s", res.Scheduled, res.Samples)
	}
	if res.AchievedRate < 58200 || res.AchievedRate > 61800 {
		t.Errorf("achieved rate = %.0f req/s, want 60000 within 3 percent", res.AchievedRate)
	}
	if res.Jitter.P99 > 50 {
		t.Errorf("the dispatch lag p99 is %.3f ms, want under 50 ms", res.Jitter.P99)
	}
	if res.Errors != 0 {
		t.Errorf("errors = %d, want a good run", res.Errors)
	}
}

func TestOpenLoopHTTP(t *testing.T) {
	srv := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()

	before := time.Now()
	res := Run(context.Background(), Config{URL: srv.URL, Rate: 1000, Requests: 300, Warmup: 100 * time.Millisecond,
		PoolStart: 64, PoolMax: 512, Expect: http.StatusOK, Timeout: 5 * time.Second})
	after := time.Now()
	// The window times are wall-clock times of the measured phase, after the warm-up.
	if res.StartNS < before.Add(100*time.Millisecond).UnixNano() || res.EndNS <= res.StartNS || res.EndNS > after.UnixNano() {
		t.Errorf("start_ns %d and end_ns %d, want a window inside [%d, %d] that follows the warm-up", res.StartNS, res.EndNS, before.UnixNano(), after.UnixNano())
	}
	if res.Errors != 0 || res.Requests != 300 || res.Scheduled != 300 || res.Overload || res.WindowFailed {
		t.Fatalf("result = %+v, want 300 good requests", res)
	}
	if res.TargetRate != 1000 || res.AchievedRate <= 0 || res.AchievedRate > 1100 {
		t.Errorf("target %v and achieved %v req/s, want about 1000", res.TargetRate, res.AchievedRate)
	}
	// The race detector slows the dispatcher on a shared runner, so the lower limit applies only without it.
	if !raceEnabled && res.AchievedRate < 500 {
		t.Errorf("achieved %v req/s, want about 1000", res.AchievedRate)
	}
	l := res.Latency
	if l.P50 <= 0 || l.P50 > l.P90 || l.P90 > l.P99 || l.P99 > l.Max || res.Service.P50 <= 0 || res.Service.Max > l.Max+0.001 {
		t.Errorf("latency %+v and service %+v are not consistent (the service time cannot be above the latency)", l, res.Service)
	}
	if res.Jitter.Max <= 0 || res.MaxInFlight < 1 || res.Concurrency < 4 {
		t.Errorf("jitter %+v, in flight %d, workers %d: want values", res.Jitter, res.MaxInFlight, res.Concurrency)
	}
	if res.Framing.ContentLength != 300 {
		t.Errorf("framing = %+v, want 300 responses with a content length", res.Framing)
	}
}

func TestOverloadStopsTheRun(t *testing.T) {
	cfg := Config{URL: "http://stub/", Rate: 2000, Requests: 8000,
		PoolStart: 2, PoolMax: 4, Expect: http.StatusOK, Timeout: 5 * time.Second}
	// The fixture must leave only the pool cap rule possible.
	if why := overloadReason(cfg.Requests, cfg.Rate); why != "" {
		t.Fatalf("the fixture can trigger the backlog rule: %s", why)
	}
	// Keep each worker busy until cancellation, so the cap timer cannot reset.
	factory := func(ctx context.Context) sender {
		return func(int64) outcome {
			<-ctx.Done()
			return outcome{err: ctx.Err()}
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*capHold)
	defer cancel()

	res := execute(ctx, cfg.withDefaults(), factory, &connStats{})
	if !res.Overload || !strings.Contains(res.OverloadReason, "cap of 4") {
		t.Fatalf("overload = %v (%q), want the pool cap reason", res.Overload, res.OverloadReason)
	}
	if err := ctx.Err(); err != nil {
		t.Errorf("the run reached its deadline before overload stopped it: %v", err)
	}
	if res.Concurrency != 4 {
		t.Errorf("workers = %d, want the cap 4", res.Concurrency)
	}
}

func TestOverloadReason(t *testing.T) {
	if got := overloadReason(5000, 1000); got != "" {
		t.Errorf("a backlog of 5 seconds gave %q, want no reason", got)
	}
	if got := overloadReason(5001, 1000); !strings.Contains(got, "5001 requests") {
		t.Errorf("a backlog above 5 seconds gave %q, want a reason", got)
	}
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCookieFileRoundRobin(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Cookie"))
		mu.Unlock()
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	path := writeFile(t, "cookies.txt", "# the sessions\ns=a\r\n\ns=b\n  \ns=c\n")
	cfg, err := parseFlags([]string{"-url", srv.URL, "-n", "9", "-c", "1", "-cookie-file", path}, os.Stderr)
	if err != nil || !slices.Equal(cfg.Cookies, []string{"s=a", "s=b", "s=c"}) {
		t.Fatalf("parseFlags = %v, %v, want 3 cookies", cfg.Cookies, err)
	}
	res := Run(context.Background(), cfg)
	if res.Errors != 0 || res.Cookies != 3 {
		t.Fatalf("result = %+v, want no errors and 3 cookies", res)
	}
	want := []string{"s=a", "s=b", "s=c", "s=a", "s=b", "s=c", "s=a", "s=b", "s=c"}
	if !slices.Equal(seen, want) {
		t.Errorf("the server saw %v, want %v", seen, want)
	}

	// In open-loop mode, request i uses cookie i modulo the count, whatever the order of the workers.
	counts := map[string]int{}
	mu.Lock()
	seen = nil
	mu.Unlock()
	res = Run(context.Background(), Config{URL: srv.URL, Rate: 2000, Requests: 90, Cookies: cfg.Cookies,
		PoolStart: 64, PoolMax: 512, Expect: http.StatusOK, Timeout: 5 * time.Second})
	mu.Lock()
	for _, c := range seen {
		counts[c]++
	}
	mu.Unlock()
	if res.Errors != 0 || counts["s=a"] != 30 || counts["s=b"] != 30 || counts["s=c"] != 30 {
		t.Errorf("open loop: errors %d, cookie counts %v, want 30 for each", res.Errors, counts)
	}
}

func TestCookieAndExpectFileErrors(t *testing.T) {
	cookies := writeFile(t, "cookies.txt", "s=a\ns=b\n")
	short := writeFile(t, "expect-short.txt", "200 2 00000000\n")
	bad := writeFile(t, "expect-bad.txt", "200 2 ABCDEF12\n200 2 00000000\n")
	empty := writeFile(t, "empty.txt", "# no line\n")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-cookie-file", filepath.Join(t.TempDir(), "missing")}, "cannot read"},
		{[]string{"-cookie-file", empty}, "has no cookie line"},
		{[]string{"-cookie-file", cookies, "-cookie", "x=y"}, "both set"},
		{[]string{"-expect-file", short}, "needs -cookie-file"},
		{[]string{"-cookie-file", cookies, "-expect-file", short}, "the counts must be equal"},
		{[]string{"-cookie-file", cookies, "-expect-file", bad}, "not '<status> <length> <crc32 hex>'"},
		{[]string{"-cookie-file", cookies, "-expect-file", empty}, "has no line"},
		{[]string{"-rate", "-1"}, "-rate is -1"},
		{[]string{"-rate", "10", "-pool-start", "8", "-pool-max", "4"}, "-pool-start is 8"},
	} {
		_, err := parseFlags(append([]string{"-url", "http://x/", "-n", "1"}, tc.args...), os.Stderr)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Try:") {
			t.Errorf("parseFlags(%q) = %v, want an error with %q and a Try: line", tc.args, err, tc.want)
		}
	}
}

func expectLine(body string) string {
	return fmt.Sprintf("200 %d %08x", len(body), crc32.ChecksumIEEE([]byte(body)))
}

func TestExpectFileChecksEveryBody(t *testing.T) {
	srv := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("body of " + r.Header.Get("Cookie")))
	}))
	defer srv.Close()

	cookies := writeFile(t, "cookies.txt", "s=a\ns=b\ns=c\n")
	good := strings.Join([]string{expectLine("body of s=a"), expectLine("body of s=b"), expectLine("body of s=c")}, "\n")
	run := func(expect string) Result {
		cfg, err := parseFlags([]string{"-url", srv.URL, "-n", "9", "-c", "2", "-cookie-file", cookies,
			"-expect-file", writeFile(t, "expect.txt", "# comment\n"+expect+"\n")}, os.Stderr)
		if err != nil {
			t.Fatal(err)
		}
		return Run(context.Background(), cfg)
	}
	if res := run(good); res.Errors != 0 || res.Mismatches != 0 {
		t.Fatalf("a matching expect file gave %+v, want no error", res)
	}
	// A wrong CRC for the second cookie: 3 of 9 responses differ.
	wrongCRC := strings.Replace(good, expectLine("body of s=b"), "200 11 00000000", 1)
	if res := run(wrongCRC); res.Errors != 3 || res.Mismatches != 3 || !strings.Contains(res.FirstError, "cookie 1") {
		t.Errorf("a wrong CRC gave errors %d, mismatches %d, first %q, want 3 and cookie 1", res.Errors, res.Mismatches, res.FirstError)
	}
	// A wrong length for the third cookie.
	wrongLen := strings.Replace(good, expectLine("body of s=c"), "200 99 "+fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte("body of s=c"))), 1)
	if res := run(wrongLen); res.Errors != 3 || res.Mismatches != 3 {
		t.Errorf("a wrong length gave errors %d, mismatches %d, want 3", res.Errors, res.Mismatches)
	}
	// A wrong status for the first cookie.
	wrongStatus := strings.Replace(good, expectLine("body of s=a"), strings.Replace(expectLine("body of s=a"), "200", "201", 1), 1)
	if res := run(wrongStatus); res.Errors != 3 || res.Mismatches != 3 {
		t.Errorf("a wrong status gave errors %d, mismatches %d, want 3", res.Errors, res.Mismatches)
	}
}

func TestConnectionCountersKeepAlive(t *testing.T) {
	srv := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()

	res := Run(context.Background(), Config{URL: srv.URL, Concurrency: 4, Requests: 400, Warmup: 50 * time.Millisecond,
		Expect: http.StatusOK, Timeout: 5 * time.Second})
	// Go 1.27.5's persistConn.wroteRequest waits only 50 ms for write completion after a response.
	// A delayed writer can cause a client close even when the sender reads the body to EOF.
	// TestConnectionCountersWriteCompletionTimeout reproduces one replacement without a server close.
	// Each stall of more than 50 ms can cause one replacement. Allow three. A broken keep-alive
	// dials for about each of the 400 requests, so the test still catches it. Keep the peak limit at four.
	if res.Errors != 0 || res.WindowFailed || res.Conns.Redials > 3 || res.Conns.ServerClosed != 0 {
		t.Fatalf("result = %+v, want a good window with at most three redials and no server close", res)
	}
	if res.Conns.PeakOpen < 1 || res.Conns.PeakOpen > 4 || res.Conns.Dials > 7 || res.Conns.ReusedRequests < 393 {
		t.Errorf("connections = %+v, want at most 4 open connections, 7 dials, and at least 393 reused requests", res.Conns)
	}
	if res.Framing.ContentLength != 400 || res.Framing.Chunked != 0 {
		t.Errorf("framing = %+v, want 400 responses with a content length", res.Framing)
	}
}

func TestFramingChunked(t *testing.T) {
	srv := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("first"))
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte("second"))
	}))
	defer srv.Close()

	res := Run(context.Background(), Config{URL: srv.URL, Concurrency: 2, Requests: 20, Expect: http.StatusOK, Timeout: 5 * time.Second})
	if res.Errors != 0 || res.Framing.Chunked != 20 || res.Framing.ContentLength != 0 || res.Bytes != 20*11 {
		t.Errorf("result = %+v, want 20 chunked responses of 11 bytes", res)
	}
}

func TestConnectionCheckFailsOnServerClose(t *testing.T) {
	srv := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "close")
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	res := Run(context.Background(), Config{URL: srv.URL, Concurrency: 2, Requests: 60, Expect: http.StatusOK, Timeout: 5 * time.Second})
	if !res.WindowFailed || res.Conns.Redials <= 5 || res.Conns.ServerClosed < 60 {
		t.Fatalf("result = %+v, want a failed window with redials and server closes", res)
	}
	if !strings.Contains(res.WindowFailure, "connections") {
		t.Errorf("window failure = %q, want a reason", res.WindowFailure)
	}
}

func TestConnectionCheckCountsIdleClose(t *testing.T) {
	// The server closes the connection after the response without a Connection header. The
	// wrapped connection sees the end of the stream before the client closes it.
	srv := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("the server cannot hijack")
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
		_ = buf.Flush()
		_ = conn.Close()
	}))
	defer srv.Close()

	res := Run(context.Background(), Config{URL: srv.URL, Concurrency: 1, Requests: 40, Expect: http.StatusOK, Timeout: 5 * time.Second})
	if !res.WindowFailed || res.Conns.ServerClosed < 30 {
		t.Errorf("result = %+v, want server closes that the wrapped connection counts", res)
	}
}

// goldenOldKeys lists the keys of the output before the open-loop work. They never change.
var goldenOldKeys = []string{"url", "concurrency", "requests", "errors", "duration_s", "rps", "latency_ms", "ttfb_ms",
	"bytes_received", "status", "first_error", "warmup_s", "gomaxprocs"}

var goldenLatencyKeys = []string{"max", "mean", "p50", "p90", "p99", "p999"}

// goldenAllKeys is the full key list of a closed-loop run. A new key needs a change here on purpose.
var goldenAllKeys = []string{"body_bytes", "body_mismatches", "bytes_received", "concurrency", "connections", "cookies", "dispatch_lag_ms",
	"duration_s", "end_ns", "errors", "first_error", "framing", "gomaxprocs", "histogram", "latency_ms", "max_in_flight", "mode", "overload",
	"overload_reason", "p999_reliable", "requests", "rps", "samples", "scheduled", "service_histogram", "service_ms", "start_ns", "status",
	"method", "target_rate", "achieved_rate", "ttfb_ms", "url", "warmup_s", "window_failed", "window_failure"}

func keysOf(m map[string]any) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func TestGoldenJSONKeysOfOldFlags(t *testing.T) {
	srv := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()

	cfg, err := parseFlags([]string{"-url", srv.URL, "-c", "2", "-n", "50", "-warmup", "10ms", "-cookie", "a=b",
		"-header", "X-One: one", "-expect", "200", "-expect-body", "ok", "-timeout", "5s"}, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(Run(context.Background(), cfg))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, k := range goldenOldKeys {
		if _, ok := got[k]; !ok {
			t.Errorf("the old key %q is missing from the output", k)
		}
	}
	for _, k := range []string{"latency_ms", "ttfb_ms"} {
		obj, ok := got[k].(map[string]any)
		if !ok || !slices.Equal(keysOf(obj), goldenLatencyKeys) {
			t.Errorf("%s = %v, want the keys %v", k, got[k], goldenLatencyKeys)
		}
	}
	want := slices.Clone(goldenAllKeys)
	slices.Sort(want)
	if keys := keysOf(got); !slices.Equal(keys, want) {
		t.Errorf("the keys of the output are\n%v\nwant\n%v", keys, want)
	}
	if got["url"] != srv.URL || got["concurrency"] != float64(2) || got["requests"] != float64(50) || got["errors"] != float64(0) ||
		got["mode"] != "closed" || got["gomaxprocs"] == nil || got["warmup_s"] != 0.01 {
		t.Errorf("the values of the old keys changed: %v", got)
	}
	if status, _ := got["status"].(map[string]any); status["200"] != float64(50) {
		t.Errorf("status = %v, want 50 responses with status 200", got["status"])
	}
}
