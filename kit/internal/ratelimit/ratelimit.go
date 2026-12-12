// Package ratelimit holds the shared client rules and bounded GCRA buckets.
package ratelimit

import (
	"math"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Limit permits Burst requests at once, then one request each Every.
type Limit struct {
	Burst int
	Every time.Duration
	Off   bool
}

// Divide scales one limit for the validated count of replicas.
func Divide(l Limit, replicas int) Limit {
	l.Burst = max(1, (l.Burst+replicas-1)/replicas)
	l.Every *= time.Duration(replicas)
	return l
}

// rule is the GCRA form of a Limit. All fields are nanoseconds.
type rule struct {
	t    int64 // the emission interval (Every)
	tau  int64 // the tolerance: (Burst-1) * Every
	full int64 // Burst * Every
	off  bool
}

func newRule(burst int, every time.Duration, off bool) rule {
	t := int64(every)
	return rule{t: t, tau: int64(burst-1) * t, full: int64(burst) * t, off: off}
}

// limitKey names one bucket. level 0 is the address (IPv4) or the /64 (IPv6),
// level 1 is the /48 of an IPv6 address, and level 2 is the shared bucket of
// the infrastructure.
type limitKey struct {
	addr  netip.Addr
	class int
	level uint8
}

const (
	levelHost  = 0
	levelWide  = 1
	levelInfra = 2

	// wideFactor is the budget of a /48 bucket as a multiple of a /64 bucket.
	wideFactor = 8
	// evictSample is the number of entries that an eviction reads.
	evictSample = 16
	// sweepChunk is the number of entries that a sweep reads before it lets
	// other requests take the lock.
	sweepChunk = 4096

	DefaultClients = 65536
	MinClients     = 1024
	MaxClients     = 4194304

	MaxBurst = 10000
	MinEvery = time.Millisecond
	MaxEvery = 24 * time.Hour
	MaxSpan  = 7 * 24 * time.Hour
)

// Limiter holds one GCRA state (the theoretical arrival time) per bucket. The
// table never holds more than max entries.
type Limiter struct {
	mu  sync.Mutex
	tat map[limitKey]int64
	max int

	host  []rule
	wide  []rule
	infra []rule
}

// ClassLimit holds the client limit and the shared infrastructure limit.
type ClassLimit struct {
	Limit
	Infrastructure Limit
}

// New creates the buckets for each class. The caller validates the limits and replicas first.
func New(rates []ClassLimit, clients, replicas int) *Limiter {
	l := &Limiter{tat: make(map[limitKey]int64), max: clients,
		host: make([]rule, len(rates)), wide: make([]rule, len(rates)), infra: make([]rule, len(rates))}
	for c, rate := range rates {
		r := Divide(rate.Limit, replicas)
		l.host[c] = newRule(r.Burst, r.Every, r.Off)
		// The /48 bucket has eight times the budget of the /64 bucket.
		l.wide[c] = newRule(r.Burst*wideFactor, r.Every/wideFactor, r.Off)
		inf := Divide(rate.Infrastructure, replicas)
		l.infra[c] = newRule(inf.Burst, inf.Every, r.Off)
	}
	return l
}

// Taken records the buckets that one request took a token from, so that a
// request which the hash queue refuses can give the token back.
type Taken struct {
	keys [2]limitKey
	step [2]int64
	n    int
	done atomic.Bool
}

// Take reports whether one request of class c is allowed. When it is not, wait
// is the time to the next token, and no bucket changes. An IPv6 client takes a
// token from its /64 bucket and from its /48 bucket, in one lock.
func (l *Limiter) Take(c int, who Client, now time.Time) (tk *Taken, wait time.Duration, ok bool) {
	var keys [2]limitKey
	var rules [2]rule
	n := 1
	switch {
	case who.Kind == KindInfra:
		keys[0], rules[0] = limitKey{class: c, level: levelInfra}, l.infra[c]
	case who.Addr.Is4():
		keys[0], rules[0] = limitKey{addr: who.Addr, class: c, level: levelHost}, l.host[c]
	default:
		keys[0], rules[0] = limitKey{addr: maskAddr(who.Addr, 64), class: c, level: levelHost}, l.host[c]
		keys[1], rules[1] = limitKey{addr: maskAddr(who.Addr, 48), class: c, level: levelWide}, l.wide[c]
		n = 2
	}
	if rules[0].off {
		return nil, 0, true
	}
	ns := now.UnixNano()
	var next [2]int64
	l.mu.Lock()
	defer l.mu.Unlock()
	ok = true
	for i := range n {
		tat := max(l.tat[keys[i]], ns)
		// A clock that stepped back cannot lock a key for longer than one full bucket.
		tat = min(tat, ns+rules[i].full)
		if tat-ns > rules[i].tau {
			ok = false
			wait = max(wait, time.Duration(tat-ns-rules[i].tau))
			continue
		}
		next[i] = tat + rules[i].t
	}
	if !ok {
		return nil, wait, false
	}
	tk = &Taken{keys: keys, n: n}
	for i := range n {
		tk.step[i] = rules[i].t
		l.putLocked(keys[i], next[i], ns)
	}
	return tk, 0, true
}

func (l *Limiter) putLocked(k limitKey, tat, now int64) {
	if _, found := l.tat[k]; !found && len(l.tat) >= l.max {
		l.evictLocked(now)
	}
	l.tat[k] = tat
}

// evictLocked frees one place. It reads a sample of entries. An entry whose bucket is
// full (tat <= now) equals no entry, so it goes first. Without one, the entry
// with the smallest tat goes, because it has the shortest penalty left.
func (l *Limiter) evictLocked(now int64) {
	var victim limitKey
	least := int64(math.MaxInt64)
	n := 0
	for k, tat := range l.tat {
		if tat <= now {
			delete(l.tat, k)
			return
		}
		if tat < least {
			victim, least = k, tat
		}
		if n++; n >= evictSample {
			break
		}
	}
	delete(l.tat, victim)
}

// Refund gives back the tokens of a request.
func (l *Limiter) Refund(tk *Taken, now time.Time) {
	if tk == nil || !tk.done.CompareAndSwap(false, true) {
		return
	}
	ns := now.UnixNano()
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range tk.n {
		tat, found := l.tat[tk.keys[i]]
		if !found {
			continue
		}
		if tat -= tk.step[i]; tat <= ns {
			delete(l.tat, tk.keys[i])
		} else {
			l.tat[tk.keys[i]] = tat
		}
	}
}

// Sweep deletes the entries whose bucket is full. It lets other requests take the
// lock after each chunk of entries.
func (l *Limiter) Sweep(now time.Time) (removed int) {
	ns := now.UnixNano()
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for k, tat := range l.tat {
		if tat <= ns {
			delete(l.tat, k)
			removed++
		}
		if n++; n%sweepChunk == 0 {
			l.mu.Unlock()
			runtime.Gosched()
			l.mu.Lock()
		}
	}
	return removed
}

func (l *Limiter) Size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.tat)
}

// maskAddr returns the first bits of an IPv6 address, with the other bits zero.
func maskAddr(a netip.Addr, bits int) netip.Addr {
	p, err := a.Prefix(bits)
	if err != nil {
		return a
	}
	return p.Addr()
}
