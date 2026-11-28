package main

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// sortedRank returns the exact nearest-rank percentile of xs. It is the reference of the histogram.
func sortedRank(xs []time.Duration, p float64) time.Duration {
	s := slices.Clone(xs)
	slices.Sort(s)
	i := int(math.Ceil(p*float64(len(s))-1e-9)) - 1
	return s[max(0, min(i, len(s)-1))]
}

func TestHistIndexRange(t *testing.T) {
	values := []int64{0, 1, 2047, 2048, 2049, 4095, 4096, 1 << 20, 123456789, 1<<40 - 1}
	for _, v := range values {
		low, high := histRange(histIndex(v))
		if v < low || v > high {
			t.Errorf("value %d is outside its index range [%d, %d]", v, low, high)
		}
		if v >= 2048 && float64(high-low) > float64(low)*0.001 {
			t.Errorf("value %d: the range [%d, %d] is wider than 0.1 percent", v, low, high)
		}
	}
	if got := histIndex(1<<40 - 1); got != histSize-1 {
		t.Errorf("the highest index = %d, want %d", got, histSize-1)
	}
	// The indexes are consecutive: the high value of one index is one below the low value of the next.
	for i := 0; i < histSize-1; i++ {
		_, high := histRange(i)
		low, _ := histRange(i + 1)
		if low != high+1 {
			t.Fatalf("index %d ends at %d, and index %d starts at %d", i, high, i+1, low)
		}
	}
}

func TestHistogramAgainstSortedReference(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	var xs []time.Duration
	h := NewHistogram()
	for range 50000 {
		// A log-normal shape, from microseconds to seconds.
		d := time.Duration(math.Exp(rng.NormFloat64()*1.5+math.Log(2e5))) + time.Microsecond
		xs = append(xs, d)
		h.Record(int64(d))
	}
	for _, p := range []float64{0.5, 0.9, 0.99, 0.999} {
		want := float64(sortedRank(xs, p))
		got := float64(h.Quantile(p))
		if math.Abs(got-want) > want*0.0011 {
			t.Errorf("p%v = %v, want %v within 0.1 percent", p, got, want)
		}
	}
	if h.Quantile(1) != h.max || h.Total() != int64(len(xs)) {
		t.Errorf("max = %d (want %d), total = %d", h.Quantile(1), h.max, h.Total())
	}
}

func TestHistogramMergeAndJSON(t *testing.T) {
	a, b, all := NewHistogram(), NewHistogram(), NewHistogram()
	for i := int64(1); i <= 1000; i++ {
		v := i * 1000
		if i%2 == 0 {
			a.Record(v)
		} else {
			b.Record(v)
		}
		all.Record(v)
	}
	a.Merge(b)
	if a.Latency() != all.Latency() {
		t.Fatalf("merged = %+v, want %+v", a.Latency(), all.Latency())
	}
	back, err := HistogramFromJSON(all.JSON())
	if err != nil || back.Latency() != all.Latency() {
		t.Fatalf("JSON round trip = %+v, %v, want %+v", back, err, all.Latency())
	}
	_, err = HistogramFromJSON(HistJSON{Counts: [][2]int64{{histSize, 1}}})
	if err == nil || !strings.Contains(err.Error(), "Try:") {
		t.Fatalf("an index out of range gave %v, want an error with a Try: line", err)
	}
	// A value above the range counts at the top index, and the maximum keeps the real value.
	h := NewHistogram()
	h.Record(1 << 50)
	if h.Quantile(0.5) != 1<<40-1 || h.max != 1<<50 {
		t.Errorf("a value above the range gave p50 %d and max %d", h.Quantile(0.5), h.max)
	}
}
