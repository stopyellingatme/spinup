package app

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/internal/ratelimit"
)

var publicClassName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

func publicConfigError(name, why string) error {
	return fmt.Errorf("app: cannot start: %s is not valid: %s\nTry: correct %s or remove it to use the default", name, why, name)
}

func publicInt(name string, def, low, high int) (int, error) {
	raw, set := os.LookupEnv(name)
	if !set {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < low || n > high {
		return 0, publicConfigError(name, fmt.Sprintf("use an integer from %d to %d", low, high))
	}
	return n, nil
}

func overlayPublic(base, over PublicLimit) PublicLimit {
	if over.Burst != 0 {
		base.Burst = over.Burst
		base.Off = false
	}
	if over.Every != 0 {
		base.Every = over.Every
		base.Off = false
	}
	if over.Off {
		base.Off = true
	}
	return base
}

func (a *App) initPublicLimits() error {
	replicas, err := ratelimit.ParseReplicas(os.LookupEnv)
	if err != nil {
		return err
	}
	clients, err := publicInt("PUBLIC_RATE_LIMIT_CLIENTS", ratelimit.DefaultClients, ratelimit.MinClients, ratelimit.MaxClients)
	if err != nil {
		return err
	}
	maxFlight := a.publicMaxInFlight
	if !a.publicMaxSet {
		maxFlight, err = publicInt("PUBLIC_MAX_IN_FLIGHT", 64, 1, 4096)
		if err != nil {
			return err
		}
	}
	if maxFlight < 1 || maxFlight > 4096 {
		return publicConfigError("WithPublicMaxInFlight", "use an integer from 1 to 4096")
	}
	off := false
	rawLimit, setLimit := os.LookupEnv("PUBLIC_RATE_LIMIT")
	if !setLimit {
		rawLimit = "on"
	}
	switch rawLimit {
	case "on":
	case "off":
		off = true
	default:
		return publicConfigError("PUBLIC_RATE_LIMIT", "use on or off")
	}
	proxies := a.publicProxies
	if !a.publicProxiesSet {
		raw, set := os.LookupEnv("AUTH_TRUSTED_PROXIES")
		if !set {
			raw = "private"
		}
		proxies = strings.Split(raw, ",")
	}
	proxySet, err := ratelimit.ParseProxySet(proxies)
	if err != nil {
		return err
	}
	used := make(map[string]bool)
	names := map[string]bool{"public": true, "webhook": true}
	for _, route := range a.public {
		used[route.class] = true
		names[route.class] = true
	}
	for name := range a.publicLimits {
		if !publicClassName.MatchString(name) {
			return publicConfigError("WithPublicLimit", "the class must match ^[a-z][a-z0-9_]{0,31}$")
		}
		names[name] = true
	}
	env := make(map[string]ratelimit.Limit)
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		suffix, ok := strings.CutPrefix(key, "PUBLIC_RATE_LIMIT_")
		if !ok || suffix == "CLIENTS" {
			continue
		}
		name := strings.ToLower(suffix)
		if !publicClassName.MatchString(name) {
			return publicConfigError(key, "the class name must match ^[a-z][a-z0-9_]{0,31}$")
		}
		l, err := ratelimit.ParseSpec(value)
		if err != nil {
			return publicConfigError(key, err.Error())
		}
		env[name] = l
		if !used[name] {
			a.logger.Warn("app: a public limit variable names no route class", "variable", key)
		}
	}
	resolve := func(name string, base PublicLimit) (PublicLimit, error) {
		if l, ok := env[name]; ok {
			base = overlayPublic(base, PublicLimit{Burst: l.Burst, Every: l.Every, Off: l.Off})
		}
		if off {
			base.Off = true
		}
		if l, ok := a.publicLimits[name]; ok {
			base = overlayPublic(base, l)
			base.Off = l.Off
			base.FailuresOnly = l.FailuresOnly
		}
		if base.Burst < 1 || base.Burst > ratelimit.MaxBurst || base.Every < ratelimit.MinEvery || base.Every > ratelimit.MaxEvery {
			return base, publicConfigError("PUBLIC_RATE_LIMIT_"+strings.ToUpper(name)+" or WithPublicLimit", "burst must be 1 to 10000 and every must be 1 ms to 24 h")
		}
		return base, nil
	}
	base, err := resolve("public", PublicLimit{Burst: 60, Every: time.Second})
	if err != nil {
		return err
	}
	l := &publicLimiter{proxies: proxySet, index: make(map[string]int), slots: make(chan struct{}, maxFlight), now: a.publicNow, counter: publicCounter()}
	if l.now == nil {
		l.now = time.Now
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	var rates []ratelimit.ClassLimit
	for _, name := range ordered {
		rate := base
		if name == "webhook" {
			rate = PublicLimit{Burst: 20, Every: 3 * time.Second, FailuresOnly: true}
		}
		if name != "public" {
			rate, err = resolve(name, rate)
			if err != nil {
				return err
			}
		}
		l.index[name] = len(l.classes)
		l.classes = append(l.classes, &publicClass{name: name, limit: rate})
		shared := ratelimit.Limit{Burst: rate.Burst, Every: rate.Every, Off: rate.Off}
		rates = append(rates, ratelimit.ClassLimit{Limit: shared, Infrastructure: shared})
	}
	l.buckets = ratelimit.New(rates, clients, replicas)
	a.publicLimiter = l
	return nil
}
