package ratelimit

import (
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	classLogin = iota
	classRegister
	numClasses
)

var t0 = time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)

func v4(s string) Client { return Client{Kind: KindAddr, Addr: netip.MustParseAddr(s)} }

func testLimiter(rate Limit, clients int) *Limiter {
	rates := make([]ClassLimit, numClasses)
	for c := range rates {
		rates[c] = ClassLimit{Limit: rate, Infrastructure: Limit{Burst: 50, Every: 320 * time.Millisecond}}
	}
	return New(rates, clients, 1)
}

func TestLimiterGCRA(t *testing.T) {
	t.Parallel()
	l := testLimiter(Limit{Burst: 3, Every: 10 * time.Second}, 1024)
	who := v4("198.51.100.7")
	for i := range 3 {
		if _, _, ok := l.Take(classLogin, who, t0); !ok {
			t.Fatalf("request %d was refused, want a burst of 3", i+1)
		}
	}
	_, wait, ok := l.Take(classLogin, who, t0)
	if ok || wait != 10*time.Second {
		t.Fatalf("4th request: ok %v, wait %s, want refused with 10s", ok, wait)
	}
	// A refused request takes no token: the wait does not grow.
	for range 5 {
		l.Take(classLogin, who, t0)
	}
	_, wait, ok = l.Take(classLogin, who, t0.Add(4*time.Second))
	if ok || wait != 6*time.Second {
		t.Fatalf("after 4s: ok %v, wait %s, want refused with 6s", ok, wait)
	}
	if _, _, ok := l.Take(classLogin, who, t0.Add(10*time.Second)); !ok {
		t.Fatal("one token must return after Every")
	}
	if _, _, ok := l.Take(classLogin, who, t0.Add(10*time.Second)); ok {
		t.Fatal("only one token returned")
	}
	// Another class and another client have their own buckets.
	if _, _, ok := l.Take(classRegister, who, t0); !ok {
		t.Fatal("register shares the bucket of login")
	}
	if _, _, ok := l.Take(classLogin, v4("198.51.100.8"), t0); !ok {
		t.Fatal("a second client shares the bucket")
	}
}

func TestLimiterClockStepBack(t *testing.T) {
	t.Parallel()
	l := testLimiter(Limit{Burst: 2, Every: time.Minute}, 1024)
	who := v4("198.51.100.7")
	late := t0.Add(24 * time.Hour)
	l.Take(classLogin, who, late)
	l.Take(classLogin, who, late)
	// The clock steps back by a day. The key must wait at most one full bucket.
	_, wait, ok := l.Take(classLogin, who, t0)
	if ok || wait > time.Minute {
		t.Fatalf("ok %v, wait %s, want refused for at most 1m", ok, wait)
	}
}

func TestLimiterOff(t *testing.T) {
	t.Parallel()
	l := testLimiter(Limit{Burst: 1, Every: time.Hour, Off: true}, 1024)
	for range 100 {
		if _, _, ok := l.Take(classLogin, v4("198.51.100.7"), t0); !ok {
			t.Fatal("an off class refused a request")
		}
	}
	if l.Size() != 0 {
		t.Errorf("an off class holds %d entries", l.Size())
	}
}

func TestLimiterBoundedMemory(t *testing.T) {
	t.Parallel()
	l := testLimiter(Limit{Burst: 20, Every: 3 * time.Second}, 1024)
	for i := range 100000 {
		l.Take(classLogin, Client{Kind: KindAddr, Addr: netip.AddrFrom4([4]byte{10 + byte(i>>16), byte(i >> 8), byte(i), 1})}, t0)
	}
	if n := l.Size(); n > 1024 {
		t.Fatalf("the table holds %d entries, want at most 1024", n)
	}
}

func TestLimiterEvictionKeepsPenalisedKeys(t *testing.T) {
	t.Parallel()
	l := testLimiter(Limit{Burst: 2, Every: time.Hour}, 1024)
	hot := v4("198.51.100.99")
	for range 2 {
		l.Take(classLogin, hot, t0)
	}
	if _, _, ok := l.Take(classLogin, hot, t0); ok {
		t.Fatal("the hot key is not penalised")
	}
	// Cold keys have one token used, so their tat is lower than the tat of the hot key.
	for i := range 20000 {
		l.Take(classLogin, Client{Kind: KindAddr, Addr: netip.AddrFrom4([4]byte{10, byte(i >> 8), byte(i), 1})}, t0)
	}
	if _, _, ok := l.Take(classLogin, hot, t0); ok {
		t.Fatal("eviction removed the penalised key, so the attacker reset it")
	}
}

func TestLimiterEvictionPrefersFullBuckets(t *testing.T) {
	t.Parallel()
	l := testLimiter(Limit{Burst: 2, Every: time.Second}, 1024)
	hot := v4("198.51.100.99")
	l.Take(classLogin, hot, t0.Add(time.Hour))
	l.Take(classLogin, hot, t0.Add(time.Hour))
	// 1024 entries from long ago are all full buckets by now.
	for i := range 1023 {
		l.Take(classLogin, Client{Kind: KindAddr, Addr: netip.AddrFrom4([4]byte{10, byte(i >> 8), byte(i), 1})}, t0)
	}
	now := t0.Add(time.Hour)
	for i := range 5000 {
		l.Take(classLogin, Client{Kind: KindAddr, Addr: netip.AddrFrom4([4]byte{172, byte(i >> 8), byte(i), 1})}, now)
	}
	if _, _, ok := l.Take(classLogin, hot, now); ok {
		t.Fatal("the hot key was evicted before the full buckets")
	}
}

func TestLimiterSweepAndRefund(t *testing.T) {
	t.Parallel()
	l := testLimiter(Limit{Burst: 2, Every: time.Minute}, 1024)
	for i := range 10 {
		l.Take(classLogin, Client{Kind: KindAddr, Addr: netip.AddrFrom4([4]byte{10, 0, 0, byte(i)})}, t0)
	}
	if l.Sweep(t0) != 0 || l.Size() != 10 {
		t.Fatalf("a sweep at t0 removed entries: size %d", l.Size())
	}
	if removed := l.Sweep(t0.Add(2 * time.Minute)); removed != 10 || l.Size() != 0 {
		t.Fatalf("removed %d, size %d, want 10 and 0", removed, l.Size())
	}
	// A refund gives the token back, once.
	who := v4("198.51.100.7")
	tk1, _, _ := l.Take(classLogin, who, t0)
	tk2, _, _ := l.Take(classLogin, who, t0)
	if _, _, ok := l.Take(classLogin, who, t0); ok {
		t.Fatal("the bucket is not empty")
	}
	l.Refund(tk2, t0)
	l.Refund(tk2, t0)
	_ = tk1
	if _, _, ok := l.Take(classLogin, who, t0); !ok {
		t.Fatal("the refund did not give a token back")
	}
	if _, _, ok := l.Take(classLogin, who, t0); ok {
		t.Fatal("a second refund of the same request gave a second token")
	}
}

func TestLimiterConcurrent(t *testing.T) {
	t.Parallel()
	l := testLimiter(Limit{Burst: 5, Every: time.Hour}, 1024)
	var passes atomic.Int64
	var wg sync.WaitGroup
	for g := range 64 {
		wg.Go(func() {
			who := v4(fmt.Sprintf("198.51.100.%d", g%8))
			for range 50 {
				if _, _, ok := l.Take(classLogin, who, t0); ok {
					passes.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if got := passes.Load(); got != 8*5 {
		t.Fatalf("%d requests passed, want the budget 40", got)
	}
}

func TestLimiterIPv6Groups(t *testing.T) {
	t.Parallel()
	l := testLimiter(Limit{Burst: 3, Every: time.Hour}, 1024)
	a := Client{Kind: KindAddr, Addr: netip.MustParseAddr("2001:db8:1:2::1")}
	sameNet := Client{Kind: KindAddr, Addr: netip.MustParseAddr("2001:db8:1:2:ffff::9")}
	otherNet := Client{Kind: KindAddr, Addr: netip.MustParseAddr("2001:db8:1:3::1")}
	for range 3 {
		l.Take(classLogin, a, t0)
	}
	if _, _, ok := l.Take(classLogin, sameNet, t0); ok {
		t.Error("two addresses of one /64 do not share a bucket")
	}
	if _, _, ok := l.Take(classLogin, otherNet, t0); !ok {
		t.Error("two /64 networks share a bucket")
	}
}

func TestLimiterIPv6WideBucket(t *testing.T) {
	t.Parallel()
	l := testLimiter(Limit{Burst: 20, Every: 3 * time.Second}, 65536)
	passes := 0
	// 100,000 requests from 100,000 addresses in 65,536 different /64 networks of one /48.
	for i := range 100000 {
		a := netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 0, 1, byte(i >> 8), byte(i), 0, 0, 0, 0, 0, 0, byte(i >> 16), 1})
		if _, _, ok := l.Take(classLogin, Client{Kind: KindAddr, Addr: a}, t0); ok {
			passes++
		}
	}
	if want := 20 * wideFactor; passes != want {
		t.Fatalf("%d requests passed, want the /48 budget %d", passes, want)
	}
	// A refused request stores no /64 entry, so the table holds the /48 bucket and the passed /64 buckets.
	if n := l.Size(); n > 20*wideFactor+1 {
		t.Errorf("the table holds %d entries, want at most %d", n, 20*wideFactor+1)
	}
}

func TestLimiterInfrastructureBucket(t *testing.T) {
	t.Parallel()
	l := testLimiter(Limit{Burst: 2, Every: time.Hour}, 1024)
	infra := Client{Kind: KindInfra}
	passes := 0
	for range 100 {
		if _, _, ok := l.Take(classLogin, infra, t0); ok {
			passes++
		}
	}
	// The infrastructure bucket is large (burst 50), and it is not unlimited.
	if passes != 50 {
		t.Fatalf("%d requests passed, want 50", passes)
	}
	if _, _, ok := l.Take(classLogin, v4("198.51.100.7"), t0); !ok {
		t.Fatal("the infrastructure bucket blocked a client with an address")
	}
}

func BenchmarkTake(b *testing.B) {
	l := testLimiter(Limit{Burst: 1000000, Every: time.Millisecond}, 65536)
	who := v4("198.51.100.7")
	b.ReportAllocs()
	for b.Loop() {
		l.Take(classLogin, who, t0)
	}
}

func TestParseLimitSpec(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   string
		want Limit
		bad  string
	}{
		{"", Limit{}, ""},
		{"off", Limit{Off: true}, ""},
		{"OFF", Limit{Off: true}, ""},
		{"burst=5", Limit{Burst: 5}, ""},
		{"every=2s", Limit{Every: 2 * time.Second}, ""},
		{"burst=60, every=1s", Limit{Burst: 60, Every: time.Second}, ""},
		{"burst=0", Limit{}, "burst must be 1 to 10000"},
		{"burst=10001", Limit{}, "burst must be 1 to 10000"},
		{"burst=x", Limit{}, "whole number"},
		{"every=0s", Limit{}, "every must be"},
		{"every=48h", Limit{}, "every must be"},
		{"every=3", Limit{}, "duration"},
		{"burst=1,burst=2", Limit{}, "unknown or repeated"},
		{"rate=1", Limit{}, "unknown or repeated"},
		{"20", Limit{}, "use off or burst"},
	} {
		got, err := ParseSpec(tc.in)
		switch {
		case tc.bad == "" && (err != nil || got != tc.want):
			t.Errorf("%q: %+v, %v; want %+v", tc.in, got, err, tc.want)
		case tc.bad != "" && (err == nil || !strings.Contains(err.Error(), tc.bad)):
			t.Errorf("%q: error %v, want %q", tc.in, err, tc.bad)
		}
	}
}

func TestReplicaDivision(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		replicas int
		burst    int
		every    time.Duration
	}{
		{1, 5, time.Second},
		{2, 3, 2 * time.Second},
		{64, 1, 64 * time.Second},
	} {
		t.Run(fmt.Sprintf("replicas=%d", tc.replicas), func(t *testing.T) {
			t.Parallel()
			limit := Limit{Burst: 5, Every: time.Second}
			l := New([]ClassLimit{{Limit: limit, Infrastructure: limit}}, 1024, tc.replicas)
			for _, who := range []Client{v4("192.0.2.17"), {Kind: KindInfra}} {
				for i := range tc.burst {
					if _, _, ok := l.Take(0, who, t0); !ok {
						t.Fatalf("request %d was refused", i+1)
					}
				}
				for _, elapsed := range []time.Duration{0, tc.every - time.Nanosecond} {
					if _, wait, ok := l.Take(0, who, t0.Add(elapsed)); ok || wait != tc.every-elapsed {
						t.Fatalf("after %s: allowed %v, wait %s, want %s", elapsed, ok, wait, tc.every-elapsed)
					}
				}
				for _, elapsed := range []time.Duration{tc.every, 2 * tc.every} {
					if _, _, ok := l.Take(0, who, t0.Add(elapsed)); !ok {
						t.Fatalf("no token after %s", elapsed)
					}
					if _, _, ok := l.Take(0, who, t0.Add(elapsed)); ok {
						t.Fatalf("more than one token after %s", elapsed)
					}
				}
			}
		})
	}
}

func TestParseReplicas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value string
		set   bool
		want  int
	}{
		{"", false, 1}, {"1", true, 1}, {"2", true, 2}, {"64", true, 64},
		{"", true, 0}, {"0", true, 0}, {"-1", true, 0}, {"65", true, 0}, {"many", true, 0},
	} {
		got, err := ParseReplicas(func(name string) (string, bool) {
			if name != "SPINUP_API_REPLICAS" {
				t.Fatalf("unexpected variable %q", name)
			}
			return tc.value, tc.set
		})
		if tc.want == 0 {
			if err == nil || !strings.Contains(err.Error(), "SPINUP_API_REPLICAS") || !strings.Contains(err.Error(), "\nTry: ") {
				t.Errorf("%q: error = %v, want the variable and a Try line", tc.value, err)
			}
		} else if err != nil || got != tc.want {
			t.Errorf("%q: replicas %d, error %v, want %d", tc.value, got, err, tc.want)
		}
	}
}
