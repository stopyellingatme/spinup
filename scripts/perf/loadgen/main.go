// Command loadgen is the HTTP load generator of the spinup performance loop (scripts/perf)
// and of the framework comparison (docs/adr/0042, issue 81).
//
// It replaces Apache Bench (ab). It sends keep-alive requests to one URL, for a fixed request
// count or for a fixed duration, after an optional warm-up. The client runs on all cores
// (GOMAXPROCS is the core count), so one client process does not limit a fast server. The
// latency goes into a fixed-size histogram (HdrHistogram layout, 3 significant digits, see
// hist.go), so a long run uses no more memory. The program sets GOGC to 400 and a memory
// limit of 1 GiB when the environment does not set GOGC or GOMEMLIMIT.
//
// It writes one JSON object to standard output:
//
//	{"url": "...", "concurrency": 32, "requests": 100000, "errors": 0, "duration_s": 1.52,
//	 "rps": 65789.4, "latency_ms": {"p50": 0.41, "p90": 0.8, "p99": 1.9, "p999": 4.2, "max": 9.1, "mean": 0.48},
//	 "status": {"200": 100000}, "first_error": "", ...}
//
// The keys above and the keys ttfb_ms, bytes_received, warmup_s, and gomaxprocs never change.
// New keys only add information: mode, target_rate, achieved_rate, samples, p999_reliable,
// service_ms, dispatch_lag_ms, max_in_flight, scheduled, overload, overload_reason,
// window_failed, window_failure, body_mismatches, cookies, connections, framing, histogram,
// and service_histogram. The histogram keys hold [index, count] pairs, so a runner can merge
// the repeats of one run (see HistJSON).
//
// A request is an error when the transport fails, when the status is not -expect, or when
// -expect-file or -expect-body does not match. The warm-up requests are not in the result.
// The ttfb_ms values are the time until the response headers arrive.
//
// The exit code is 0 when the run is good, 1 when a request failed, when the run is
// overloaded, or when the connection check failed (the JSON is still written), and 2 for a
// usage error.
//
// # Closed loop (the default)
//
// -c workers each send one request at a time, so the load follows the server speed. The
// latency is the time from the send to the end of the response.
//
// # Open loop (-rate)
//
// With -rate R, request i is due at start + i/R on the monotonic clock. The dispatcher sleeps
// until the next due time, and on each wake it hands all due requests to the workers. The
// pool starts with -pool-start workers and grows to -pool-max workers. The latency is the
// completion time minus the scheduled time, so a stall of the server shows in every request
// that waited (this removes coordinated omission, the method of wrk2). service_ms is the
// uncorrected time from the real send. dispatch_lag_ms is the send time minus the scheduled
// time. Because of the batching, it is the jitter of the dispatcher.
//
// The run sets overload and stops when the backlog (due and not started requests) is more
// than 5 seconds of the rate, or when the pool is at its cap and requests still wait. With
// -keep-going the run does not stop, and it keeps the flag. In open-loop mode, p999 is 0
// when the run has fewer than 10,000 samples (p999_reliable is false).
//
// # Connection check
//
// A wrapped dialer counts the dials, the connections that the server closed, and the
// connections that the client reused. The framing key counts the responses with
// Content-Length, with chunked encoding, and with another framing. The run sets window_failed
// when the dials exceed the needed connections by more than 5, or when the closed
// connections are more than 0.5 percent of the requests.
//
// # Flags
//
//	-url URL           the URL to load (required)
//	-method METHOD     the request method (default GET)
//	-body-file FILE    the request body for every request
//	-c N               closed loop: the workers (default 32)
//	-n N | -d D        the measured requests, or the measured duration (set one)
//	-warmup D          the warm-up before the measured part (at the rate in open loop)
//	-rate R            open loop: R requests each second
//	-pool-start N      open loop: the first workers (default 64)
//	-pool-max N        open loop: the most workers (default 512)
//	-keep-going        open loop: do not stop at overload
//	-cookie VALUE      one Cookie header value for every request
//	-cookie-file FILE  one Cookie header value for each line, used round-robin
//	-expect-file FILE  for each cookie: "<status> <body length> <crc32 hex>"
//	-expect CODE       the expected status (default 200)
//	-expect-body TEXT  a text that every body must contain
//	-header 'N: V'     a header for every request (repeatable)
//	-timeout D         the timeout of one request (default 10s)
//
// The cookie file has one line for each session: the full value of a Cookie header, for
// example "spinup_session=abc". It ignores empty lines and lines that start with "#". The
// expect file has one line for each cookie, in the same order: the status, the body length
// in bytes, and the CRC-32 (IEEE) of the body as 8 lowercase hex digits, separated by one
// space. The program compares every response with the line of the cookie that it sent. It
// does not decode the body.
//
// Examples:
//
//	go run ./scripts/perf/loadgen -url http://127.0.0.1:8080/healthz -c 32 -d 5s -warmup 1s
//	go run ./scripts/perf/loadgen -url http://127.0.0.1:8080/api/notes?limit=50 -n 20000 -cookie 'session=abc'
//	go run ./scripts/perf/loadgen -url http://127.0.0.1:8080/healthz -rate 20000 -d 20s -warmup 5s
//	go run ./scripts/perf/loadgen -url http://127.0.0.1:8080/api/notes -rate 5000 -d 20s \
//	    -pool-start 64 -pool-max 256 -cookie-file cookies.txt -expect-file expect.txt
//
// To build a static linux/arm64 binary, run scripts/perf/loadgen/build-linux.sh <path>.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime/debug"
	"strings"
	"time"
)

// Config is the parsed command line of one load run.
type Config struct {
	URL         string
	Method      string
	BodyFile    string
	Body        []byte
	Concurrency int
	Requests    int64
	Duration    time.Duration
	Warmup      time.Duration
	Cookie      string
	Expect      int
	Timeout     time.Duration
	Headers     http.Header
	ExpectBody  string

	Rate       float64       // requests each second in open-loop mode (0 is closed loop)
	PoolStart  int           // open loop: the first workers
	PoolMax    int           // open loop: the most workers
	KeepGoing  bool          // open loop: set the overload flag, but do not stop
	CookieFile string        // the path of -cookie-file
	ExpectFile string        // the path of -expect-file
	Cookies    []string      // the cookies, in round-robin order (from -cookie-file or -cookie)
	Expects    []Expectation // the expected answer for each cookie
}

// Latency holds the latency percentiles of a run in milliseconds (nearest rank).
type Latency struct {
	P50  float64 `json:"p50"`
	P90  float64 `json:"p90"`
	P99  float64 `json:"p99"`
	P999 float64 `json:"p999"`
	Max  float64 `json:"max"`
	Mean float64 `json:"mean"`
}

// ConnResult is the connection check of the measured window.
type ConnResult struct {
	Dials          int64 `json:"dials"`           // connections that the client opened in the window
	Redials        int64 `json:"redials"`         // dials above the connections that the window needed
	ServerClosed   int64 `json:"server_closed"`   // connections that the server closed
	PeakOpen       int64 `json:"peak_open"`       // the most connections open at one time
	ReusedRequests int64 `json:"reused_requests"` // requests that used a connection that was already open
}

// FramingResult counts the responses for each framing.
type FramingResult struct {
	ContentLength int64 `json:"content_length"`
	Chunked       int64 `json:"chunked"`
	Other         int64 `json:"other"`
}

// Result is the JSON output of one load run. The first group of fields is the old output
// and its keys never change. The second group only adds keys.
type Result struct {
	URL         string         `json:"url"`
	Concurrency int            `json:"concurrency"`
	Requests    int64          `json:"requests"`
	Errors      int64          `json:"errors"`
	DurationS   float64        `json:"duration_s"`
	RPS         float64        `json:"rps"`
	Latency     Latency        `json:"latency_ms"`
	TTFB        Latency        `json:"ttfb_ms"`
	Bytes       int64          `json:"bytes_received"`
	Status      map[string]int `json:"status"`
	FirstError  string         `json:"first_error"`
	WarmupS     float64        `json:"warmup_s"`
	GOMAXPROCS  int            `json:"gomaxprocs"`
	StartNS     int64          `json:"start_ns"` // Unix time in ns of the start of the measured window, after the warm-up
	EndNS       int64          `json:"end_ns"`   // Unix time in ns of the end of the measured window

	Method           string        `json:"method"`
	BodyBytes        int           `json:"body_bytes"`
	Mode             string        `json:"mode"` // "closed" or "open"
	TargetRate       float64       `json:"target_rate"`
	AchievedRate     float64       `json:"achieved_rate"`
	Samples          int64         `json:"samples"`
	P999Reliable     bool          `json:"p999_reliable"`
	Service          Latency       `json:"service_ms"`      // the uncorrected time from the real send
	Jitter           Latency       `json:"dispatch_lag_ms"` // the send time minus the scheduled time
	MaxInFlight      int64         `json:"max_in_flight"`
	Scheduled        int64         `json:"scheduled"`
	Overload         bool          `json:"overload"`
	OverloadReason   string        `json:"overload_reason"`
	WindowFailed     bool          `json:"window_failed"`
	WindowFailure    string        `json:"window_failure"`
	Mismatches       int64         `json:"body_mismatches"`
	Cookies          int           `json:"cookies"`
	Conns            ConnResult    `json:"connections"`
	Framing          FramingResult `json:"framing"`
	Histogram        HistJSON      `json:"histogram"`
	ServiceHistogram HistJSON      `json:"service_histogram"`
}

func main() {
	cfg, err := parseFlags(os.Args[1:], os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	// The client allocates little. A high GOGC and a memory limit keep the garbage collector
	// off the hot path and keep the memory bounded. The environment overrides both.
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(400)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(1 << 30)
	}
	res := Run(context.Background(), cfg)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(res); err != nil {
		fmt.Fprintf(os.Stderr, "loadgen: cannot write the result: %v\nTry: check standard output\n", err)
		os.Exit(1)
	}
	switch {
	case res.Errors > 0:
		fmt.Fprintf(os.Stderr, "loadgen: %d of %d requests failed (first: %s)\nTry: check the server log and the URL\n",
			res.Errors, res.Requests, res.FirstError)
		os.Exit(1)
	case res.Overload:
		fmt.Fprintf(os.Stderr, "loadgen: the run is overloaded: %s\nTry: lower -rate, or raise -pool-max, or check the server\n", res.OverloadReason)
		os.Exit(1)
	case res.WindowFailed:
		fmt.Fprintf(os.Stderr, "loadgen: the connection check failed: %s\nTry: check the keep-alive setting of the server and any proxy\n", res.WindowFailure)
		os.Exit(1)
	}
}

// parseFlags reads the command line. It returns a usage error with a Try: line.
func parseFlags(args []string, out io.Writer) (Config, error) {
	fs := flag.NewFlagSet("loadgen", flag.ContinueOnError)
	fs.SetOutput(out)
	var cfg Config
	fs.StringVar(&cfg.URL, "url", "", "the URL to load (required)")
	fs.StringVar(&cfg.Method, "method", http.MethodGet, "the request method")
	fs.StringVar(&cfg.BodyFile, "body-file", "", "a file with the request body")
	fs.IntVar(&cfg.Concurrency, "c", 32, "closed loop: the number of concurrent keep-alive workers")
	fs.Int64Var(&cfg.Requests, "n", 0, "the number of measured requests (or use -d)")
	fs.DurationVar(&cfg.Duration, "d", 0, "the measured duration (or use -n)")
	fs.DurationVar(&cfg.Warmup, "warmup", 0, "the warm-up duration before the measured requests")
	fs.StringVar(&cfg.Cookie, "cookie", "", "the value of a Cookie header for every request")
	fs.IntVar(&cfg.Expect, "expect", http.StatusOK, "the expected status code (another status is an error)")
	fs.DurationVar(&cfg.Timeout, "timeout", 10*time.Second, "the timeout of one request")
	fs.Var(headerValue{headers: &cfg.Headers}, "header", "an HTTP header for every request, in 'Name: value' form")
	fs.StringVar(&cfg.ExpectBody, "expect-body", "", "a body substring required in every response")
	fs.Float64Var(&cfg.Rate, "rate", 0, "open loop: requests each second (for example -rate 20000); the latency starts at the scheduled time")
	fs.IntVar(&cfg.PoolStart, "pool-start", defaultPoolMin, "open loop: the first workers")
	fs.IntVar(&cfg.PoolMax, "pool-max", defaultPoolMax, "open loop: the most workers")
	fs.BoolVar(&cfg.KeepGoing, "keep-going", false, "open loop: set the overload flag, but do not stop the run")
	fs.StringVar(&cfg.CookieFile, "cookie-file", "", "a file with one Cookie header value for each line, used round-robin")
	fs.StringVar(&cfg.ExpectFile, "expect-file", "", "a file with '<status> <body length> <crc32 hex>' for each cookie")
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	switch {
	case cfg.URL == "":
		return cfg, errors.New("loadgen: -url is missing\nTry: loadgen -url http://127.0.0.1:8080/healthz -d 5s")
	case cfg.Concurrency < 1:
		return cfg, fmt.Errorf("loadgen: -c is %d, and it must be 1 or more\nTry: -c 32", cfg.Concurrency)
	case (cfg.Requests > 0) == (cfg.Duration > 0):
		return cfg, errors.New("loadgen: set exactly one of -n and -d\nTry: -n 20000 or -d 5s")
	case cfg.Requests < 0 || cfg.Duration < 0 || cfg.Warmup < 0 || cfg.Timeout <= 0:
		return cfg, errors.New("loadgen: -n, -d, -warmup, and -timeout cannot be negative\nTry: -d 5s -warmup 1s")
	case cfg.Rate < 0 || cfg.Rate != cfg.Rate || cfg.Rate > 5e6:
		return cfg, fmt.Errorf("loadgen: -rate is %v, and it must be from 0 to 5000000\nTry: -rate 20000", cfg.Rate)
	case cfg.Rate > 0 && (cfg.PoolStart < 1 || cfg.PoolMax < cfg.PoolStart):
		return cfg, fmt.Errorf("loadgen: -pool-start is %d and -pool-max is %d, and the start must be 1 or more and not above the maximum\nTry: -pool-start 64 -pool-max 512",
			cfg.PoolStart, cfg.PoolMax)
	case cfg.CookieFile != "" && cfg.Cookie != "":
		return cfg, errors.New("loadgen: -cookie and -cookie-file are both set\nTry: use -cookie-file with one line for one cookie")
	case cfg.ExpectFile != "" && cfg.CookieFile == "":
		return cfg, errors.New("loadgen: -expect-file needs -cookie-file, because each line belongs to one cookie\nTry: -cookie-file cookies.txt -expect-file expect.txt")
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return cfg, fmt.Errorf("loadgen: -url %q is not an http or https URL\nTry: -url http://127.0.0.1:8080/healthz", cfg.URL)
	}
	if _, err := http.NewRequestWithContext(context.Background(), cfg.Method, cfg.URL, nil); err != nil {
		return cfg, fmt.Errorf("loadgen: -method %q is invalid: %w\nTry: -method POST", cfg.Method, err)
	}
	if cfg.BodyFile != "" {
		cfg.Body, err = os.ReadFile(cfg.BodyFile)
		if err != nil {
			return cfg, fmt.Errorf("loadgen: cannot read -body-file %q: %w\nTry: check the file path and read access", cfg.BodyFile, err)
		}
	}
	if cfg.CookieFile != "" {
		if cfg.Cookies, err = ReadCookieFile(cfg.CookieFile); err != nil {
			return cfg, err
		}
	}
	if cfg.ExpectFile != "" {
		if cfg.Expects, err = ReadExpectFile(cfg.ExpectFile); err != nil {
			return cfg, err
		}
		if len(cfg.Expects) != len(cfg.Cookies) {
			return cfg, fmt.Errorf("loadgen: %s has %d lines and %s has %d lines, and the counts must be equal\nTry: write one expect line for each cookie, in the same order",
				cfg.ExpectFile, len(cfg.Expects), cfg.CookieFile, len(cfg.Cookies))
		}
	}
	return cfg, nil
}

// headerValue parses one repeatable -header flag.
type headerValue struct{ headers *http.Header }

func (v headerValue) String() string { return "" }

func (v headerValue) Set(value string) error {
	name, content, ok := strings.Cut(value, ":")
	name = strings.TrimSpace(name)
	content = strings.TrimSpace(content)
	if !ok || name == "" || content == "" {
		return fmt.Errorf("loadgen: -header %q is not 'Name: value'\nTry: -header 'Authorization: Bearer token'", value)
	}
	if *v.headers == nil {
		*v.headers = make(http.Header)
	}
	v.headers.Add(name, content)
	return nil
}

// newTransport returns a keep-alive transport with one idle connection for each worker. The
// dialer counts the connections in stats.
func newTransport(cfg Config, stats *connStats) *http.Transport {
	conns := cfg.Concurrency
	if cfg.Rate > 0 {
		conns = cfg.PoolMax
	}
	dialer := newCountedDialer(cfg.Timeout, stats)
	return &http.Transport{
		DialContext:         dialer.DialContext,
		MaxIdleConns:        conns,
		MaxIdleConnsPerHost: conns,
		MaxConnsPerHost:     conns,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
	}
}
