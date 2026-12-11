package app

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/httpx"
)

// Option configures an App during construction.
type Option func(*App)

// WithRequestTimeout sets the request context timeout, overriding REQUEST_TIMEOUT.
// Nonpositive values use the default of 30 seconds. Handlers must honor cancellation.
func WithRequestTimeout(timeout time.Duration) Option {
	return func(a *App) { a.requestTimeout = timeout }
}

// WithRequestTimeoutExempt exempts matching requests from the application deadline.
// Use it for streaming, SSE, or websocket routes. Devtools routes are already exempt.
// Each call adds a predicate. A request is exempt when any predicate returns true.
// Predicates must support concurrent calls. A nil predicate adds nothing.
func WithRequestTimeoutExempt(exempt func(*http.Request) bool) Option {
	return func(a *App) {
		if exempt != nil {
			a.timeoutExempt = append(a.timeoutExempt, exempt)
		}
	}
}

// WithName sets the application name returned by /version.
func WithName(name string) Option { return func(a *App) { a.name = name } }

// WithVersion sets the application version returned by /version.
func WithVersion(version string) Option { return func(a *App) { a.version = version } }

// WithLogger sets the application logger. A nil logger selects the default logger.
func WithLogger(l *slog.Logger) Option { return func(a *App) { a.logger = l } }

// WithConfig sets the common settings. Nonpositive port and shutdown timeout use defaults.
// An empty or invalid log level uses info.
func WithConfig(cfg config.Base) Option { return func(a *App) { a.config = cfg } }

// WithRoutes adds a route registrar. Registrars run in option order during New.
func WithRoutes(routes func(mux *http.ServeMux)) Option {
	return func(a *App) { a.routes = append(a.routes, routes) }
}

// WithMiddleware adds middleware inside the default chain, in option order.
func WithMiddleware(middleware ...httpx.Middleware) Option {
	return func(a *App) { a.middleware = append(a.middleware, middleware...) }
}

// WithReadiness registers a named readiness check. A later registration replaces it.
// Checks must honor context cancellation and support concurrent requests.
func WithReadiness(name string, check func(ctx context.Context) error) Option {
	return func(a *App) { a.readiness[name] = check }
}

// WithCommand registers a named command. A later registration replaces it.
func WithCommand(name string, run func(ctx context.Context, args []string) error) Option {
	return func(a *App) { a.commands[name] = run }
}

// WithShutdown adds a shutdown hook. Hooks run in reverse option order after serving stops.
// Hooks share the server shutdown deadline and must honor context cancellation.
func WithShutdown(hook func(ctx context.Context) error) Option {
	return func(a *App) { a.shutdown = append(a.shutdown, hook) }
}

// DrainTimeout is the time that the drain hooks share.
const DrainTimeout = 5 * time.Second

// WithDrain adds a drain hook. Drain hooks run when shutdown starts, before the
// HTTP server stops. Use one to end long-lived responses, such as SSE streams.
// Hooks run in reverse option order and share one deadline of DrainTimeout.
// A hook must return when its context ends. A nil hook adds nothing.
func WithDrain(hook func(ctx context.Context) error) Option {
	return func(a *App) {
		if hook != nil {
			a.drain = append(a.drain, hook)
		}
	}
}

// WithAddr overrides the listen address. An empty address uses the configured port.
func WithAddr(addr string) Option { return func(a *App) { a.addr = addr } }

// WithAPIDocs provides the embedded OpenAPI document and enables reference mounting.
// The reference mounts in development, or when config.Base.APIDocs is true.
func WithAPIDocs(spec fs.FS) Option {
	return func(a *App) { a.apiDocs = true; a.apiSpec = spec }
}

// DefaultPublicMaxBody is the body limit of a public route with no PublicMaxBody option: 1 MiB.
const DefaultPublicMaxBody = 1 << 20

// PublicOption changes one public route.
type PublicOption func(*publicRoute)

// PublicMaxBody sets the body limit of the route in bytes. A value below 1 panics.
func PublicMaxBody(n int64) PublicOption {
	return func(p *publicRoute) { p.maxBody = n }
}

// WithPublicRoute mounts handler on pattern outside the middleware of WithMiddleware.
// Use it for a route that a vendor calls with a signature. The handler checks the signature itself.
// The pattern needs a method and a path that starts with /api/. New panics for another
// pattern, for a nil handler, and for a body limit below 1. The route keeps the default
// middleware, the request deadline, and the trace span. It gets no session, no CSRF check,
// and no API key check, so the handler must not use RequireUser, RequireRole, or
// RequireOperator. A read past the body limit returns *http.MaxBytesError.
func WithPublicRoute(pattern string, handler http.Handler, opts ...PublicOption) Option {
	return func(a *App) {
		route := &publicRoute{pattern: pattern, handler: handler, maxBody: DefaultPublicMaxBody, class: "public"}
		for _, opt := range opts {
			opt(route)
		}
		a.public = append(a.public, route)
	}
}

// publicRoute is one route of WithPublicRoute.
type publicRoute struct {
	pattern   string
	handler   http.Handler
	maxBody   int64
	class     string
	unlimited bool
}

// check panics when the route is not valid. A wrong route is a programming error.
func (p *publicRoute) check() {
	if !publicClassName.MatchString(p.class) {
		panic(publicConfigError("PublicRateLimit", "the class must match ^[a-z][a-z0-9_]{0,31}$"))
	}
	method, path, found := strings.Cut(strings.TrimSpace(p.pattern), " ")
	path = strings.TrimLeft(path, " \t")
	if !found || method == "" || strings.Contains(method, "/") {
		panic(fmt.Sprintf("app.WithPublicRoute: pattern %q has no method. Try: start the pattern with a method, for example \"POST /api/webhooks/{source}\"", p.pattern))
	}
	if !strings.HasPrefix(path, "/api/") {
		panic(fmt.Sprintf("app.WithPublicRoute: pattern %q has a path outside /api/. Try: use a path that starts with /api/", p.pattern))
	}
	if p.handler == nil {
		panic(fmt.Sprintf("app.WithPublicRoute: pattern %q has a nil handler. Try: give a handler to the route", p.pattern))
	}
	if p.maxBody < 1 {
		panic(fmt.Sprintf("app.PublicMaxBody: limit %d of pattern %q is below 1. Try: give a limit of 1 byte or more", p.maxBody, p.pattern))
	}
}
