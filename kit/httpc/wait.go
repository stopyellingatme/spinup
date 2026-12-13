package httpc

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Backoff computes the wait before a new try.
// The zero value means a base of 500 ms, a limit of 30 s, and full jitter.
type Backoff struct {
	Base time.Duration
	Max  time.Duration
	// Rand returns a value in [0, 1). Zero means math/rand/v2. Tests set it.
	Rand func() float64
}

// Wait returns the wait before try number attempt. The first new try is 1.
// The value is Rand() * min(Max, Base * 2^(attempt-1)).
func (b Backoff) Wait(attempt int) time.Duration {
	base, limit := b.Base, b.Max
	if base <= 0 {
		base = 500 * time.Millisecond
	}
	if limit <= 0 {
		limit = 30 * time.Second
	}
	delay := min(base, limit)
	for i := 1; i < attempt && delay < limit; i++ {
		if delay > limit/2 {
			delay = limit
		} else {
			delay *= 2
		}
	}
	random := b.Rand
	if random == nil {
		random = rand.Float64
	}
	return time.Duration(random() * float64(delay))
}

// RetryAfter reads the Retry-After header as seconds or as an HTTP date. It reports false with no usable value.
func RetryAfter(h http.Header, now time.Time) (time.Duration, bool) {
	value := strings.TrimSpace(h.Get("Retry-After"))
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 || seconds > int64((1<<63-1)/time.Second) {
			return 0, false
		}
		return time.Duration(seconds) * time.Second, true
	}
	date, err := http.ParseTime(value)
	if err != nil || date.Before(now) {
		return 0, false
	}
	return date.Sub(now), true
}

// Sleep waits for d, or until ctx ends. It returns the error of ctx when ctx ends first.
func Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Retry calls fn up to attempts times. fn reports whether a new try is correct.
// Between two tries Retry sleeps for b.Wait. It returns the last error of fn.
// Retry does not repeat a call when the destination guard refuses an address.
func Retry(ctx context.Context, attempts int, b Backoff, fn func(ctx context.Context, attempt int) (again bool, err error)) error {
	var last error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		again, err := fn(ctx, attempt)
		last = err
		var refused *destinationError
		if !again || errors.As(err, &refused) || attempt == attempts {
			return last
		}
		if err := Sleep(ctx, b.Wait(attempt)); err != nil {
			return err
		}
	}
	return last
}
