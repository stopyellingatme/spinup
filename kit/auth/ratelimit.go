package auth

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/internal/ratelimit"
)

// Limit is one rate limit for one kind of request: Burst requests at once, then
// one more request each Every. A zero Burst or Every keeps the default of the
// class. Off turns the class off.
type Limit struct {
	Burst int
	Every time.Duration
	Off   bool
}

// RateLimits holds the per-client limits of the auth endpoints (ADR 0016).
// A zero field keeps the default. The defaults are:
//
//	Login         burst 20,  every 3s    POST /api/auth/login
//	Register      burst 20,  every 20s   POST /api/auth/register
//	ResetRequest  burst 10,  every 30s   POST /api/auth/reset/request
//	ResetConfirm  burst 10,  every 30s   POST /api/auth/reset/confirm, and the
//	                                     invitation routes POST /api/auth/invitations/lookup
//	                                     and POST /api/auth/invitations/accept
//	OIDCCallback  burst 100, every 1s    GET /api/auth/oidc/{provider}/callback
//
// Clients is the number of client entries that the API keeps in memory, for all
// classes together. The default is 65536.
type RateLimits struct {
	Login, Register, ResetRequest, ResetConfirm, OIDCCallback Limit
	Clients                                                   int
}

// WithRateLimits sets the per-client limits of the auth endpoints. A field that
// the call sets wins over the environment (AUTH_RATE_LIMIT and
// AUTH_RATE_LIMIT_<CLASS>). A non-zero Burst or Every in a Limit turns the
// class on, also when the environment says off.
func WithRateLimits(r RateLimits) Option { return func(o *options) { o.rates = r } }

// WithTrustedProxies sets the addresses of the reverse proxies that the API
// trusts to write X-Forwarded-For. An item is a CIDR, a bare address, or one of
// the words private, loopback, and none. Without items, the API trusts nobody.
// The call wins over AUTH_TRUSTED_PROXIES. The default is private.
func WithTrustedProxies(items ...string) Option {
	return func(o *options) { o.proxies, o.proxiesSet = items, true }
}

// limitClass is a kind of limited request. Each class has its own buckets.
type limitClass uint8

const (
	classLogin limitClass = iota
	classRegister
	classResetRequest
	classResetConfirm
	classOIDCCallback
	numClasses
)

type classInfo struct {
	name   string // the metric attribute and the log field
	env    string // the suffix of the AUTH_RATE_LIMIT_ variable
	action string // the text of the 429 detail
	def    Limit
	infra  Limit // zero Every means "scale with GOMAXPROCS"
}

var classes = [numClasses]classInfo{
	classLogin:        {"login", "LOGIN", "sign-in attempts", Limit{20, 3 * time.Second, false}, Limit{Burst: 50}},
	classRegister:     {"register", "REGISTER", "sign-up attempts", Limit{20, 20 * time.Second, false}, Limit{Burst: 50}},
	classResetRequest: {"reset_request", "RESET_REQUEST", "password reset requests", Limit{10, 30 * time.Second, false}, Limit{Burst: 50}},
	classResetConfirm: {"reset_confirm", "RESET_CONFIRM", "password reset attempts", Limit{10, 30 * time.Second, false}, Limit{Burst: 50}},
	classOIDCCallback: {"oidc_callback", "OIDC_CALLBACK", "sign-in attempts", Limit{100, time.Second, false}, Limit{200, 50 * time.Millisecond, false}},
}

// The limited routes. Routes, ResetRoutes, TeamRoutes, and the middleware read these names, so the
// patterns of the mux and the check cannot drift apart.
const (
	pathRegister     = "/api/auth/register"
	pathLogin        = "/api/auth/login"
	pathResetRequest = "/api/auth/reset/request"
	pathResetConfirm = "/api/auth/reset/confirm"
	pathInviteLookup = "/api/auth/invitations/lookup"
	pathInviteAccept = "/api/auth/invitations/accept"

	patternOIDCCallback = "GET /api/auth/oidc/{provider}/callback"
)

// limitedRoutes holds the path segments of the limited routes. An empty segment
// stands for the {provider} wildcard.
var limitedRoutes = [...]struct {
	class limitClass
	get   bool // GET (and HEAD) instead of POST
	segs  []string
}{
	{classRegister, false, routeSegments(pathRegister)},
	{classLogin, false, routeSegments(pathLogin)},
	{classResetRequest, false, routeSegments(pathResetRequest)},
	{classResetConfirm, false, routeSegments(pathResetConfirm)},
	// The two public invitation routes check a token, as the reset confirm does (ADR 0043 section 13.6).
	{classResetConfirm, false, routeSegments(pathInviteLookup)},
	{classResetConfirm, false, routeSegments(pathInviteAccept)},
	{classOIDCCallback, true, routeSegments(strings.TrimPrefix(patternOIDCCallback, "GET "))},
}

// routeSegments splits the path of a mux pattern into its segments. A wildcard
// segment becomes empty.
func routeSegments(pattern string) []string {
	segs := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	for i, seg := range segs {
		if strings.HasPrefix(seg, "{") {
			segs[i] = ""
		}
	}
	return segs
}

// routeClass returns the class of a request that the rate limit covers. It
// matches the path with the rules of http.ServeMux: it compares the escaped
// path segment by segment, and unescapes each segment before the compare. Thus
// /%61pi/auth/login is the login route, as for the mux. An encoded slash (%2F)
// stays inside its segment and never separates two segments.
func routeClass(r *http.Request) (limitClass, bool) {
	var get bool
	switch r.Method {
	case http.MethodPost:
	case http.MethodGet, http.MethodHead:
		get = true
	default:
		return 0, false
	}
	path := r.URL.EscapedPath()
	for _, route := range limitedRoutes {
		if route.get == get && matchSegments(path, route.segs) {
			return route.class, true
		}
	}
	return 0, false
}

// matchSegments reports whether the escaped path has exactly the segments segs.
// An empty item of segs matches any segment that is not empty.
func matchSegments(path string, segs []string) bool {
	for _, want := range segs {
		rest, ok := strings.CutPrefix(path, "/")
		if !ok {
			return false
		}
		seg := rest
		path = ""
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			seg, path = rest[:i], rest[i:]
		}
		if strings.IndexByte(seg, '%') >= 0 {
			seg = unescapeSegment(seg)
		}
		if want == "" {
			if seg == "" {
				return false
			}
		} else if seg != want {
			return false
		}
	}
	return path == ""
}

// unescapeSegment unescapes one path segment as http.ServeMux does: a segment
// with an invalid escape stays as it is.
func unescapeSegment(seg string) string {
	u, err := url.PathUnescape(seg)
	if err != nil {
		return seg
	}
	return u
}

// limiter keeps the auth metrics beside the shared buckets.
type limiter struct {
	*ratelimit.Limiter
	rejected [numClasses]atomic.Int64
	counter  metric.Int64Counter
}

type limiterConfig struct {
	clients  int
	replicas int
}

const (
	defaultClients = ratelimit.DefaultClients
	minClients     = ratelimit.MinClients
	maxClients     = ratelimit.MaxClients
	maxBurst       = ratelimit.MaxBurst
	minEvery       = ratelimit.MinEvery
	maxEvery       = ratelimit.MaxEvery
	maxSpan        = ratelimit.MaxSpan
)

func newLimiter(rates [numClasses]Limit, cfg limiterConfig, procs int) *limiter {
	limits := make([]ratelimit.ClassLimit, numClasses)
	for c, r := range rates {
		inf := classes[c].infra
		if inf.Every == 0 {
			// One hash takes about 0.16 CPU-seconds.
			inf.Every = max(minEvery, 320*time.Millisecond/time.Duration(max(1, procs)))
		}
		limits[c] = ratelimit.ClassLimit{Limit: ratelimit.Limit(r), Infrastructure: ratelimit.Limit(inf)}
	}
	l := &limiter{Limiter: ratelimit.New(limits, cfg.clients, cfg.replicas)}
	if counter, err := otel.Meter("github.com/stopyellingatme/spinup/kit/auth").Int64Counter("auth.rate_limited",
		metric.WithDescription("Auth requests that the per-client rate limit refused.")); err == nil {
		l.counter = counter
	}
	return l
}

// sweep preserves the cleanup call of Auth.
func (l *limiter) sweep(now time.Time) int { return l.Sweep(now) }

// rateSettings are the environment variables of the rate limit. The kit reads
// them with config.LoadFrom and a lookup function, like the OIDC settings. It
// does not read a .env file.
type rateSettings struct {
	Replicas     int
	Switch       string `env:"AUTH_RATE_LIMIT"`
	Login        string `env:"AUTH_RATE_LIMIT_LOGIN"`
	Register     string `env:"AUTH_RATE_LIMIT_REGISTER"`
	ResetRequest string `env:"AUTH_RATE_LIMIT_RESET_REQUEST"`
	ResetConfirm string `env:"AUTH_RATE_LIMIT_RESET_CONFIRM"`
	OIDCCallback string `env:"AUTH_RATE_LIMIT_OIDC_CALLBACK"`
	Clients      int    `env:"AUTH_RATE_LIMIT_CLIENTS"`
	Proxies      string `env:"AUTH_TRUSTED_PROXIES"`
}

func (s rateSettings) spec(c limitClass) (name, value string) {
	switch c {
	case classLogin:
		return "AUTH_RATE_LIMIT_LOGIN", s.Login
	case classRegister:
		return "AUTH_RATE_LIMIT_REGISTER", s.Register
	case classResetRequest:
		return "AUTH_RATE_LIMIT_RESET_REQUEST", s.ResetRequest
	case classResetConfirm:
		return "AUTH_RATE_LIMIT_RESET_CONFIRM", s.ResetConfirm
	default:
		return "AUTH_RATE_LIMIT_OIDC_CALLBACK", s.OIDCCallback
	}
}

func (r RateLimits) limit(c limitClass) Limit {
	return [numClasses]Limit{r.Login, r.Register, r.ResetRequest, r.ResetConfirm, r.OIDCCallback}[c]
}

// loadRateSettings reads the environment through lookup.
func loadRateSettings(lookup func(string) (string, bool)) (rateSettings, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	var s rateSettings
	if err := config.LoadFrom(&s, lookup, os.ReadFile); err != nil {
		return s, fmt.Errorf("auth: cannot start: %w", err)
	}
	replicas, err := ratelimit.ParseReplicas(lookup)
	if err != nil {
		return s, fmt.Errorf("auth: cannot start: %w", err)
	}
	s.Replicas = replicas
	return s, nil
}

func envError(name, value, why, try string) error {
	return fmt.Errorf("auth: cannot start: %s %q is not valid: %s\nTry: %s", name, value, why, try)
}

// parseSwitch reads the value of AUTH_RATE_LIMIT.
func parseSwitch(s string) (off bool, err error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "on", "true", "1":
		return false, nil
	case "off", "false", "0":
		return true, nil
	}
	return false, envError("AUTH_RATE_LIMIT", s, "use on or off", "set AUTH_RATE_LIMIT=off to turn the rate limit off, or remove it to use the default")
}

// resolveRates merges the defaults, the environment, and the code option, in that
// order of precedence: the option wins over the environment, and the environment wins
// over the default.
func resolveRates(opt RateLimits, s rateSettings) (rates [numClasses]Limit, cfg limiterConfig, err error) {
	allOff, err := parseSwitch(s.Switch)
	if err != nil {
		return rates, limiterConfig{}, err
	}
	for c := range numClasses {
		info := classes[c]
		l := info.def
		name, raw := s.spec(c)
		parsed, err := ratelimit.ParseSpec(raw)
		fromEnv := Limit(parsed)
		if err != nil {
			return rates, limiterConfig{}, envError(name, raw, err.Error(), fmt.Sprintf("set %s=burst=%d,every=%s, or remove it to use the default", name, info.def.Burst, info.def.Every))
		}
		l = overlay(l, fromEnv)
		if allOff {
			l.Off = true
		}
		o := opt.limit(c)
		if o.Burst < 0 || o.Every < 0 {
			return rates, limiterConfig{}, fmt.Errorf("auth: cannot start: the %s limit has a negative burst or interval\nTry: pass a positive Burst and Every to auth.WithRateLimits", info.name)
		}
		l = overlay(l, o)
		if !l.Off {
			if l.Burst < 1 || l.Burst > maxBurst || l.Every < minEvery || l.Every > maxEvery || time.Duration(l.Burst)*l.Every > maxSpan {
				return rates, limiterConfig{}, fmt.Errorf("auth: cannot start: the %s limit burst=%d,every=%s is not valid: burst must be 1 to %d, every must be %s to %s, and burst times every at most %s\nTry: correct %s or the values of auth.WithRateLimits",
					info.name, l.Burst, l.Every, maxBurst, minEvery, maxEvery, maxSpan, name)
			}
		}
		rates[c] = l
	}
	clients := defaultClients
	if s.Clients != 0 {
		clients = s.Clients
		if clients < minClients || clients > maxClients {
			return rates, limiterConfig{}, envError("AUTH_RATE_LIMIT_CLIENTS", strconv.Itoa(clients), fmt.Sprintf("use %d to %d", minClients, maxClients), "set AUTH_RATE_LIMIT_CLIENTS=65536, or remove it to use the default")
		}
	}
	if opt.Clients != 0 {
		clients = opt.Clients
		if clients < minClients || clients > maxClients {
			return rates, limiterConfig{}, fmt.Errorf("auth: cannot start: RateLimits.Clients %d is out of range\nTry: use %d to %d in auth.WithRateLimits", clients, minClients, maxClients)
		}
	}
	return rates, limiterConfig{clients: clients, replicas: s.Replicas}, nil
}

// overlay applies the fields that over sets. A non-zero Burst or Every turns the
// class on, unless over turns it off.
func overlay(base, over Limit) Limit {
	if over.Burst != 0 {
		base.Burst, base.Off = over.Burst, false
	}
	if over.Every != 0 {
		base.Every, base.Off = over.Every, false
	}
	if over.Off {
		base.Off = true
	}
	return base
}

// allow runs the per-client check of a request that Middleware receives. It
// returns false after it wrote the 429 answer. A request that the check covers
// carries the tokens it took, so that busy can give them back.
func (a *Auth) allow(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	if a.limits == nil {
		return r, true
	}
	c, ok := routeClass(r)
	if !ok {
		return r, true
	}
	who := a.proxies.Resolve(r)
	if who.Kind == ratelimit.KindExempt {
		return r, true
	}
	if who.Kind == ratelimit.KindInfra {
		a.warnInfrastructure(r)
	}
	now := a.now()
	tk, wait, ok := a.limits.Take(int(c), who, now)
	if !ok {
		a.limits.rejected[c].Add(1)
		a.tooMany(w, r, c, wait)
		return r, false
	}
	if tk != nil {
		r = r.WithContext(context.WithValue(r.Context(), limitContextKey, tk))
	}
	return r, true
}

// refundLimit gives back the tokens of r. A request that the hash queue refuses
// did no password work, so it must not use up the budget of an honest client.
func (a *Auth) refundLimit(r *http.Request) {
	if a.limits == nil {
		return
	}
	if tk, ok := r.Context().Value(limitContextKey).(*ratelimit.Taken); ok {
		a.limits.Refund(tk, a.now())
	}
}

// tooMany answers a request that the rate limit refused.
func (a *Auth) tooMany(w http.ResponseWriter, r *http.Request, c limitClass, wait time.Duration) {
	seconds := max(1, int(math.Ceil(wait.Seconds())))
	noStore(w)
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	if a.limits.counter != nil {
		a.limits.counter.Add(r.Context(), 1, metric.WithAttributes(attribute.String("class", classes[c].name)))
	}
	if c == classOIDCCallback {
		// The callback is a browser navigation. A problem page would end the sign-in
		// flow in raw JSON, so go to the login page with an error code.
		http.Redirect(w, r, "/login?error=rate_limited", http.StatusSeeOther)
		return
	}
	unit := "seconds"
	if seconds == 1 {
		unit = "second"
	}
	httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusTooManyRequests,
		Detail: fmt.Sprintf("Too many %s from your network. Try again in %d %s.", classes[c].action, seconds, unit)})
}

const (
	logSweepInterval = time.Minute
	warnInterval     = 10 * time.Minute
)

// warnInfrastructure logs at most once in warnInterval that requests share the
// infrastructure bucket. The log has no address.
func (a *Auth) warnInfrastructure(r *http.Request) {
	now := a.now().UnixNano()
	last := a.warnedAt.Load()
	if last != 0 && now-last < int64(warnInterval) || !a.warnedAt.CompareAndSwap(last, now) {
		return
	}
	a.logger.WarnContext(r.Context(), "auth: requests from a trusted proxy have no client address, so they share one rate limit",
		"request_id", httpx.RequestIDFrom(r.Context()),
		"try", "make the web service send X-Forwarded-For (ADDRESS_HEADER=X-Forwarded-For), or set AUTH_TRUSTED_PROXIES")
}

// logRejections writes one line when the last interval had refusals. It never
// writes an address.
func (a *Auth) logRejections() {
	if a.limits == nil {
		return
	}
	var attrs []any
	total := int64(0)
	for c := range numClasses {
		if n := a.limits.rejected[c].Swap(0); n > 0 {
			attrs = append(attrs, classes[c].name, n)
			total += n
		}
	}
	if total == 0 {
		return
	}
	attrs = append(attrs, "try", "raise AUTH_RATE_LIMIT_<CLASS> if real users hit the limit, or set AUTH_TRUSTED_PROXIES if all clients show one address")
	a.logger.Warn("auth: rate limited requests in the last minute", attrs...)
}
