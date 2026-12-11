package httpc_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/httpc"
)

func TestBackoff(t *testing.T) {
	b := httpc.Backoff{Base: time.Second, Max: 5 * time.Second, Rand: func() float64 { return 0.5 }}
	for i, want := range []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 2500 * time.Millisecond, 2500 * time.Millisecond} {
		if got := b.Wait(i + 1); got != want {
			t.Errorf("attempt %d = %s, want %s", i+1, got, want)
		}
	}
	b = httpc.Backoff{Rand: func() float64 { return 0.5 }}
	if b.Wait(1) != 250*time.Millisecond || b.Wait(1000) != 15*time.Second {
		t.Fatal("wrong defaults or overflow")
	}
	for _, attempt := range []int{1, 1000} {
		if d := (httpc.Backoff{}).Wait(attempt); d < 0 || d >= 30*time.Second || (attempt == 1 && d >= 500*time.Millisecond) {
			t.Fatal(d)
		}
	}
}
func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{"", 0, false}, {"3", 3 * time.Second, true}, {"0", 0, true}, {"-1", 0, false}, {"bad", 0, false}, {"999999999999999999", 0, false},
		{now.Add(5 * time.Second).Format(http.TimeFormat), 5 * time.Second, true}, {now.Add(-time.Second).Format(http.TimeFormat), 0, false},
	} {
		got, ok := httpc.RetryAfter(http.Header{"Retry-After": {tc.value}}, now)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%q = %s %t", tc.value, got, ok)
		}
	}
}
func TestSleep(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := httpc.Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := httpc.Sleep(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
}
func TestRetry(t *testing.T) {
	last := errors.New("last failure")
	for _, again := range []bool{false, true} {
		calls := 0
		err := httpc.Retry(context.Background(), 3, httpc.Backoff{Rand: func() float64 { return 0 }}, func(_ context.Context, attempt int) (bool, error) {
			calls++
			if attempt != calls {
				t.Error(attempt)
			}
			return again, last
		})
		want := 1
		if again {
			want = 3
		}
		if calls != want || !errors.Is(err, last) {
			t.Fatalf("calls = %d, error = %v", calls, err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	calls := 0
	err := httpc.Retry(ctx, 3, httpc.Backoff{Base: time.Hour, Max: time.Hour, Rand: func() float64 { return 0.5 }}, func(context.Context, int) (bool, error) {
		calls++
		cancel()
		return true, last
	})
	if calls != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("calls = %d, error = %v", calls, err)
	}
	calls = 0
	if err := httpc.Retry(context.Background(), 3, httpc.Backoff{}, func(context.Context, int) (bool, error) { calls++; return false, nil }); err != nil || calls != 1 {
		t.Fatal(calls, err)
	}
}

func TestRetryDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Time{})
	defer cancel()
	err := httpc.Retry(ctx, 3, httpc.Backoff{}, func(context.Context, int) (bool, error) {
		t.Fatal("Retry called the callback after the deadline")
		return false, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
