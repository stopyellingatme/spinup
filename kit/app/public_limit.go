package app

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/internal/ratelimit"
)

// PublicLimit is the limit of one class of public routes.
type PublicLimit struct {
	// Burst is the count of requests that pass at once. The range is 1 to 10000.
	Burst int
	// Every is the time for one more request. The range is 1 ms to 24 h.
	Every time.Duration
	// Off turns the class off.
	Off bool
	// FailuresOnly takes a token only when the handler calls CountPublicFailure.
	FailuresOnly bool
}

// PublicRateLimit assigns a class to a public route. The default class is public.
// The class must match ^[a-z][a-z0-9_]{0,31}$.
func PublicRateLimit(class string) PublicOption {
	return func(p *publicRoute) { p.class = class }
}

// NoPublicRateLimit removes the rate check from a public route. The semaphore still applies.
func NoPublicRateLimit() PublicOption { return func(p *publicRoute) { p.unlimited = true } }

// WithPublicLimit sets a class limit. Zero Burst and Every keep the inherited values.
// A class with no setting inherits the public limit. Code settings override the environment.
func WithPublicLimit(class string, l PublicLimit) Option {
	return func(a *App) {
		if a.publicLimits == nil {
			a.publicLimits = make(map[string]PublicLimit)
		}
		a.publicLimits[class] = l
	}
}

// WithPublicTrustedProxies sets the proxies trusted to supply X-Forwarded-For.
// Items accept CIDRs, addresses, private, loopback, and none. No items means no trust.
// The default is AUTH_TRUSTED_PROXIES, then private.
func WithPublicTrustedProxies(items ...string) Option {
	return func(a *App) { a.publicProxies, a.publicProxiesSet = items, true }
}

// WithPublicMaxInFlight sets the bound of public requests in each process, from 1 to 4096.
// The default is PUBLIC_MAX_IN_FLIGHT, then 64. Replica division does not apply.
func WithPublicMaxInFlight(n int) Option {
	return func(a *App) { a.publicMaxInFlight, a.publicMaxSet = n, true }
}

type publicClass struct {
	name     string
	limit    PublicLimit
	rejected atomic.Int64
}

type publicLimiter struct {
	buckets *ratelimit.Limiter
	proxies ratelimit.ProxySet
	classes []*publicClass
	index   map[string]int
	slots   chan struct{}
	counter metric.Int64Counter
	now     func() time.Time
}

type publicRequestKey struct{}

type publicRequestLimit struct {
	limiter *publicLimiter
	class   int
	client  ratelimit.Client
	mu      sync.Mutex
	wait    time.Duration
}

func (s *publicRequestLimit) take() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client.Kind == ratelimit.KindExempt {
		return false
	}
	_, wait, ok := s.limiter.buckets.Take(s.class, s.client, s.limiter.now())
	s.wait = wait
	return !ok
}

// CountPublicFailure takes a token for a failed check on a FailuresOnly public route.
// It returns true when the client has no token. Other requests return false.
func CountPublicFailure(r *http.Request) (limited bool) {
	s, ok := r.Context().Value(publicRequestKey{}).(*publicRequestLimit)
	if !ok || !s.limiter.classes[s.class].limit.FailuresOnly {
		return false
	}
	return s.take()
}

// WritePublicRateLimited writes the public 429 problem with Retry-After and no-store.
func WritePublicRateLimited(w http.ResponseWriter, r *http.Request) {
	seconds := 1
	if s, ok := r.Context().Value(publicRequestKey{}).(*publicRequestLimit); ok {
		s.mu.Lock()
		seconds = max(1, int(math.Ceil(s.wait.Seconds())))
		s.mu.Unlock()
		class := s.limiter.classes[s.class]
		class.rejected.Add(1)
		if s.limiter.counter != nil {
			s.limiter.counter.Add(r.Context(), 1, metric.WithAttributes(attribute.String("class", class.name)))
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", fmt.Sprint(seconds))
	httpx.WriteProblem(w, r, httpx.Problem{Type: "urn:spinup:problem:rate_limited", Status: http.StatusTooManyRequests,
		Detail: fmt.Sprintf("Too many requests from this address to this route. Try again in %d seconds.", seconds)})
}

func publicBusy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "1")
	httpx.WriteProblem(w, r, httpx.Problem{Type: "urn:spinup:problem:public_busy", Status: http.StatusServiceUnavailable,
		Detail: "The server is busy. Try: send the request again after the time in Retry-After."})
}

func (l *publicLimiter) wrap(route *publicRoute, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case l.slots <- struct{}{}:
			defer func() { <-l.slots }()
		default:
			publicBusy(w, r)
			return
		}
		if !route.unlimited {
			c := l.index[route.class]
			s := &publicRequestLimit{limiter: l, class: c, client: l.proxies.Resolve(r)}
			r = r.WithContext(context.WithValue(r.Context(), publicRequestKey{}, s))
			if !l.classes[c].limit.FailuresOnly && s.take() {
				WritePublicRateLimited(w, r)
				return
			}
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, route.maxBody)
		}
		next.ServeHTTP(w, r)
	})
}

// maintainPublicLimits stops with the server. Construction starts no goroutine.
func (a *App) maintainPublicLimits(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.publicLimiter.buckets.Sweep(a.publicLimiter.now())
				a.logPublicRejections()
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (a *App) logPublicRejections() {
	var attrs []any
	for _, class := range a.publicLimiter.classes {
		if n := class.rejected.Swap(0); n > 0 {
			attrs = append(attrs, class.name, n)
		}
	}
	if len(attrs) > 0 {
		a.logger.Warn("app: public requests refused in the last minute", attrs...)
	}
}

func publicCounter() metric.Int64Counter {
	counter, _ := otel.Meter("github.com/stopyellingatme/spinup/kit/app").Int64Counter("app.public_rate_limited",
		metric.WithDescription("Public requests refused by the client rate limit."))
	return counter
}
