package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	minP999Samples = 10000 // the open-loop p99.9 needs this many samples
	overloadSecs   = 5     // the backlog limit in seconds of the rate
	defaultPoolMin = 64
	defaultPoolMax = 512
	capHold        = time.Second // the pool must stay at its cap with waiting requests this long
)

// worker is the state of one worker goroutine.
type worker struct {
	id         int
	status     map[int]int
	bytes      int64
	errs       int64
	mismatches int64
	closeResp  int64
	framing    [3]int64
	first      string
}

func newWorker(id int) *worker { return &worker{id: id, status: map[int]int{}} }

// recorder collects the measured requests of one phase.
type recorder struct {
	open      bool // the run has a rate, so the service time differs from the latency
	latency   *shardedHist
	service   *shardedHist
	ttfb      *shardedHist
	mu        sync.Mutex
	workers   []*worker
	maxFlight atomic.Int64
	lastEnd   atomic.Int64 // the time of the last completion, in nanoseconds after the phase start
}

func newRecorder(open bool) *recorder {
	return &recorder{open: open, latency: newShardedHist(), service: newShardedHist(), ttfb: newShardedHist()}
}

func (r *recorder) add(w *worker) {
	r.mu.Lock()
	r.workers = append(r.workers, w)
	r.mu.Unlock()
}

func (r *recorder) noteInFlight(n int64) {
	for {
		cur := r.maxFlight.Load()
		if n <= cur || r.maxFlight.CompareAndSwap(cur, n) {
			return
		}
	}
}

func (r *recorder) lastEndOrZero() int64 {
	if r == nil {
		return 0
	}
	return r.lastEnd.Load()
}

func (r *recorder) noteEnd(ns int64) {
	for {
		cur := r.lastEnd.Load()
		if ns <= cur || r.lastEnd.CompareAndSwap(cur, ns) {
			return
		}
	}
}

// record adds one finished request. The latency is the time from the scheduled send time
// and the service time is the time from the real send time. In closed-loop mode both are equal.
func (r *recorder) record(w *worker, out outcome, latency, service time.Duration) {
	r.latency.Record(w.id, int64(latency))
	if r.open {
		r.service.Record(w.id, int64(service))
	}
	if out.ttfb > 0 {
		r.ttfb.Record(w.id, int64(out.ttfb))
	}
	w.bytes += out.bytes
	if out.err == nil {
		w.framing[out.framing]++
		if out.closeResp {
			w.closeResp++
		}
	}
	switch {
	case out.err != nil:
		w.errs++
		if w.first == "" {
			w.first = out.err.Error()
		}
	case out.fail != failNone:
		w.status[out.code]++
		w.errs++
		if out.fail == failExpect {
			w.mismatches++
		}
		if w.first == "" {
			w.first = out.failText
		}
	default:
		w.status[out.code]++
	}
}

// Run sends the load of cfg and returns the result. It never returns an error: failed
// requests are counted in Result.Errors.
func Run(ctx context.Context, cfg Config) Result {
	cfg = cfg.withDefaults()
	stats := &connStats{}
	tr := newTransport(cfg, stats)
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: cfg.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return execute(ctx, cfg, newSenderFactory(client, cfg), stats)
}

// withDefaults fills the fields that a Config built in code can leave empty.
func (cfg Config) withDefaults() Config {
	if cfg.Method == "" {
		cfg.Method = http.MethodGet
	}
	if len(cfg.Cookies) == 0 && cfg.Cookie != "" {
		cfg.Cookies = []string{cfg.Cookie}
	}
	if cfg.PoolStart <= 0 {
		cfg.PoolStart = defaultPoolMin
	}
	if cfg.PoolMax <= 0 {
		cfg.PoolMax = max(defaultPoolMax, cfg.PoolStart)
	}
	cfg.PoolMax = max(cfg.PoolMax, cfg.PoolStart)
	return cfg
}

// execute runs the warm-up and the measured phase with the senders of factory.
func execute(ctx context.Context, cfg Config, factory senderFactory, stats *connStats) Result {
	open := cfg.Rate > 0
	pool := cfg.PoolStart
	if cfg.Warmup > 0 {
		wctx, cancel := context.WithTimeout(ctx, cfg.Warmup)
		if open {
			// The warm-up runs at the rate, and its pool size carries to the measured phase.
			o := runOpen(wctx, cfg, factory, nil, cfg.Warmup, 0, pool)
			pool = max(pool, o.poolPeak)
		} else {
			runClosed(wctx, factory, cfg, nil, nil)
		}
		// The open loop returns when its last scheduled request ends, which can be before the
		// warm-up time ends. Wait for the full warm-up, so that the measured window follows it.
		<-wctx.Done()
		cancel()
	}

	before := stats.snapshot()
	rec := newRecorder(open)
	windowStart := time.Now() // wall clock of the measured window, for the monitor lines of the runner
	var op openOutcome
	var elapsed time.Duration
	if open {
		op = runOpen(ctx, cfg, factory, rec, cfg.Duration, cfg.Requests, pool)
		elapsed = op.elapsed
	} else {
		var budget *atomic.Int64
		mctx := ctx
		if cfg.Requests > 0 {
			budget = new(atomic.Int64)
			budget.Store(cfg.Requests)
		} else {
			var cancel context.CancelFunc
			mctx, cancel = context.WithTimeout(ctx, cfg.Duration)
			defer cancel()
		}
		start := time.Now()
		runClosed(mctx, factory, cfg, budget, rec)
		elapsed = time.Since(start)
	}
	after := stats.snapshot()
	windowEnd := time.Now()
	res := summarize(cfg, rec, op, elapsed, before, after)
	res.StartNS, res.EndNS = windowStart.UnixNano(), windowEnd.UnixNano()
	return res
}

// runClosed runs cfg.Concurrency workers until ctx ends or the budget is spent. With a
// recorder, each worker records its requests.
func runClosed(ctx context.Context, factory senderFactory, cfg Config, budget *atomic.Int64, rec *recorder) {
	var seq atomic.Int64
	var wg sync.WaitGroup
	for id := range cfg.Concurrency {
		w := newWorker(id)
		if rec != nil {
			rec.add(w)
		}
		wg.Go(func() {
			send := factory(ctx)
			for ctx.Err() == nil {
				if budget != nil && budget.Add(-1) < 0 {
					return
				}
				idx := seq.Add(1) - 1
				t := time.Now()
				out := send(idx)
				d := time.Since(t)
				if out.err != nil && ctx.Err() != nil {
					return // the duration ended during the request: the request does not count
				}
				if rec != nil {
					rec.record(w, out, d, d)
				}
			}
		})
	}
	wg.Wait()
}

// openOutcome is what the open-loop dispatcher reports about its own work.
type openOutcome struct {
	scheduled int64
	poolPeak  int
	overload  bool
	reason    string
	lag       *Histogram // the send time minus the scheduled time
	elapsed   time.Duration
}

// overloadReason returns a reason when the backlog is over the limit. The backlog is the
// number of requests that are due and that no worker has started.
func overloadReason(backlog int64, rate float64) string {
	if limit := int64(rate * overloadSecs); backlog > limit {
		return fmt.Sprintf("the backlog is %d requests, and it is more than %d seconds of the rate %.0f", backlog, overloadSecs, rate)
	}
	return ""
}

// runOpen sends requests at cfg.Rate. Request i is due at start + i/rate on the monotonic
// clock. On each wake, the dispatcher hands all due requests to the workers. The pool starts
// with startPool workers and grows to cfg.PoolMax. With a duration, the dispatcher stops at
// the end of the duration. With a count, it stops after the count. The function returns after
// all handed requests finish.
func runOpen(ctx context.Context, cfg Config, factory senderFactory, rec *recorder, duration time.Duration, count int64, startPool int) openOutcome {
	rate := cfg.Rate
	interval := float64(time.Second) / rate
	total := int64(math.MaxInt64)
	if count > 0 {
		total = count
	}
	if duration > 0 {
		total = min(total, int64(math.Ceil(float64(duration)/interval)))
	}
	qcap := int(min(int64(rate*overloadSecs)+4096, 1<<24))
	jobs := make(chan int64, qcap)
	ictx, cancel := context.WithCancel(ctx)
	defer cancel()

	var started, busy atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	schedule := func(i int64) time.Time { return start.Add(time.Duration(float64(i) * interval)) }
	poolSize := 0
	spawn := func(n int) {
		for range n {
			w := newWorker(poolSize)
			poolSize++
			if rec != nil {
				rec.add(w)
			}
			wg.Go(func() {
				send := factory(ictx)
				for idx := range jobs {
					if ictx.Err() != nil {
						continue // the run stopped: drop the queued requests
					}
					started.Add(1)
					b := busy.Add(1)
					sent := time.Now()
					if rec != nil {
						rec.noteInFlight(b)
					}
					out := send(idx)
					end := time.Now()
					busy.Add(-1)
					if out.err != nil && ictx.Err() != nil {
						continue
					}
					if rec != nil {
						rec.noteEnd(int64(end.Sub(start)))
						rec.record(w, out, end.Sub(schedule(idx)), end.Sub(sent))
					}
				}
			})
		}
	}
	spawn(startPool)

	o := openOutcome{lag: NewHistogram()}
	stop := func(reason string) {
		if !o.overload {
			o.overload, o.reason = true, reason
		}
	}
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var next int64
	var capSince time.Time // when the pool began to stay at its cap with waiting requests
dispatch:
	for next < total && ictx.Err() == nil {
		due := schedule(next)
		now := time.Now()
		if wait := due.Sub(now); wait > 0 {
			timer.Reset(wait)
			select {
			case <-timer.C:
			case <-ictx.Done():
				break dispatch
			}
			now = time.Now()
		}
		// All requests with a scheduled time up to now are due. Request next is due for sure.
		dueCount := min(max(int64(float64(now.Sub(start))/interval)+1, next+1), total)
		if why := overloadReason(dueCount-started.Load(), rate); why != "" {
			stop(why)
			if !cfg.KeepGoing {
				break
			}
		}
		for ; next < dueCount; next++ {
			select {
			case jobs <- next:
				o.lag.Record(int64(now.Sub(schedule(next))))
			default:
				stop(fmt.Sprintf("the queue of %d requests is full", qcap))
				break dispatch
			}
		}
		// The pool is saturated when every worker is busy and requests still wait. Idle workers
		// that did not read the queue yet do not count, so a burst does not grow the pool.
		if queued := len(jobs); queued > 0 && int(busy.Load()) >= poolSize {
			if poolSize >= cfg.PoolMax {
				// A short pause does not count. The pool must stay at its cap for capHold.
				if capSince.IsZero() {
					capSince = now
				}
				if now.Sub(capSince) >= capHold {
					stop(fmt.Sprintf("the pool is at its cap of %d workers, and %d requests wait", cfg.PoolMax, queued))
					if !cfg.KeepGoing {
						break
					}
				}
			} else {
				spawn(min(queued, cfg.PoolMax-poolSize))
			}
		} else {
			capSince = time.Time{}
		}
	}
	if o.overload && !cfg.KeepGoing {
		cancel()
	}
	close(jobs)
	wg.Wait()
	o.scheduled, o.poolPeak = next, poolSize
	o.elapsed = time.Since(start)
	if last := time.Duration(rec.lastEndOrZero()); last > 0 && !o.overload {
		// The rate uses the time of the last completion. A run that waits for a slow
		// request shows the wait in the rate.
		o.elapsed = last
	}
	return o
}

// summarize merges the worker states into one Result.
func summarize(cfg Config, rec *recorder, op openOutcome, elapsed time.Duration, before, after connSnapshot) Result {
	open := cfg.Rate > 0
	res := Result{URL: cfg.URL, Method: cfg.Method, BodyBytes: len(cfg.Body), Concurrency: cfg.Concurrency, Status: map[string]int{},
		DurationS: round(elapsed.Seconds(), 3), WarmupS: cfg.Warmup.Seconds(), GOMAXPROCS: runtime.GOMAXPROCS(0),
		Mode: "closed", Cookies: len(cfg.Cookies)}
	var closeResp int64
	for _, w := range rec.workers {
		res.Bytes += w.bytes
		res.Errors += w.errs
		res.Mismatches += w.mismatches
		closeResp += w.closeResp
		res.Framing.ContentLength += w.framing[framingLength]
		res.Framing.Chunked += w.framing[framingChunked]
		res.Framing.Other += w.framing[framingOther]
		if res.FirstError == "" {
			res.FirstError = w.first
		}
		for code, n := range w.status {
			res.Status[strconv.Itoa(code)] += n
		}
	}
	lat := rec.latency.Merge()
	res.Requests = lat.Total()
	res.Samples = res.Requests
	if res.Requests == 0 && res.Errors > 0 {
		res.Requests = res.Errors
	}
	if elapsed > 0 {
		res.RPS = round(float64(lat.Total())/elapsed.Seconds(), 1)
	}
	res.AchievedRate = res.RPS
	res.Latency = lat.Latency()
	res.TTFB = rec.ttfb.Merge().Latency()
	res.Histogram = lat.JSON()
	svc := lat
	if open {
		res.Mode = "open"
		res.Concurrency = op.poolPeak
		res.TargetRate = cfg.Rate
		svc = rec.service.Merge()
		res.Jitter = op.lag.Latency()
		res.Overload, res.OverloadReason = op.overload, op.reason
		res.Scheduled = op.scheduled
	}
	res.Service = svc.Latency()
	res.ServiceHistogram = svc.JSON()
	res.MaxInFlight = rec.maxFlight.Load()
	if !open {
		res.MaxInFlight = int64(cfg.Concurrency)
	}
	res.P999Reliable = res.Samples >= minP999Samples
	if open && !res.P999Reliable {
		res.Latency.P999, res.Service.P999, res.TTFB.P999, res.Jitter.P999 = 0, 0, 0, 0
	}

	res.Conns = ConnResult{Dials: after.dials - before.dials, PeakOpen: after.peakOpen,
		ServerClosed: after.serverClosed - before.serverClosed + closeResp}
	needed := max(after.peakOpen-before.open, 0)
	res.Conns.Redials = max(res.Conns.Dials-needed, 0)
	res.Conns.ReusedRequests = max(res.Requests-res.Conns.Dials, 0)
	switch {
	case res.Conns.Redials > 5:
		res.WindowFailed = true
		res.WindowFailure = fmt.Sprintf("the client opened %d connections more than the %d that it needed, so the server or a proxy closes connections",
			res.Conns.Redials, needed)
	case float64(res.Conns.ServerClosed) > 0.005*float64(res.Requests):
		res.WindowFailed = true
		res.WindowFailure = fmt.Sprintf("the server closed %d connections for %d requests, and the limit is 0.5 percent",
			res.Conns.ServerClosed, res.Requests)
	}
	return res
}
