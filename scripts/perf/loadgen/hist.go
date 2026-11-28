package main

import (
	"fmt"
	"math"
	"math/bits"
	"sync/atomic"
	"time"
)

// The histogram has the layout of HdrHistogram with 3 significant digits. A value is in
// nanoseconds. The relative error of a percentile is 0.1 percent or less.
//
// The sub-bucket count is 2048. The bucket b holds the values from 2^(b+10) up to 2^(b+11)-1
// with a step of 2^b, except bucket 0, which holds the values 0 to 2047 with a step of 1.
// The index of a value v is:
//
//	b := max(0, bitlen(v) - 11)   // bitlen(v | 2047) in code
//	index := b*1024 + (v >> b)
//
// The inverse of an index i is: b = 0 and sub = i when i < 2048. Otherwise b = i/1024 - 1
// and sub = i - b*1024. The lowest value of the index is sub << b. The highest value is
// (sub << b) + (1 << b) - 1. The runner merges repeats when it adds the counts of equal
// indexes. The JSON form is HistJSON.
const (
	histSubMagnitude = 11 // 2^11 = 2048 sub-buckets
	histSubHalf      = 1 << (histSubMagnitude - 1)
	histSubMask      = 1<<histSubMagnitude - 1
	histMaxBits      = 40 // the highest value is 2^40-1 ns (about 18 minutes)
	histSize         = (histMaxBits-histSubMagnitude+1)*histSubHalf + histSubHalf*2 - histSubHalf
	histMaxValue     = int64(1)<<histMaxBits - 1
	histShards       = 8
)

// Histogram counts values with a fixed memory size. Record is safe for concurrent use.
type Histogram struct {
	counts []int64
	total  int64
	sum    int64
	max    int64
}

// NewHistogram returns an empty histogram.
func NewHistogram() *Histogram { return &Histogram{counts: make([]int64, histSize)} }

// histIndex returns the index of the value v (0 <= v <= histMaxValue).
func histIndex(v int64) int {
	b := bits.Len64(uint64(v)|histSubMask) - histSubMagnitude
	return b*histSubHalf + int(v>>b)
}

// histRange returns the lowest and the highest value of the index i.
func histRange(i int) (low, high int64) {
	b, sub := 0, i
	if i >= 2*histSubHalf {
		b = i/histSubHalf - 1
		sub = i - b*histSubHalf
	}
	low = int64(sub) << b
	return low, low + int64(1)<<b - 1
}

// Record adds one value in nanoseconds. A negative value counts as 0. A value above the
// range counts at the highest index, and Max keeps the real value.
func (h *Histogram) Record(ns int64) {
	ns = max(ns, 0)
	atomic.AddInt64(&h.counts[histIndex(min(ns, histMaxValue))], 1)
	atomic.AddInt64(&h.total, 1)
	atomic.AddInt64(&h.sum, ns)
	for {
		cur := atomic.LoadInt64(&h.max)
		if ns <= cur || atomic.CompareAndSwapInt64(&h.max, cur, ns) {
			return
		}
	}
}

// Total returns the number of recorded values.
func (h *Histogram) Total() int64 { return atomic.LoadInt64(&h.total) }

// Merge adds the values of o to h. It is not safe while other goroutines call Record on o.
func (h *Histogram) Merge(o *Histogram) {
	for i, c := range o.counts {
		if c != 0 {
			h.counts[i] += c
		}
	}
	h.total += o.total
	h.sum += o.sum
	h.max = max(h.max, o.max)
}

// Quantile returns the nearest-rank value for p (0 < p <= 1) in nanoseconds. It returns the
// highest value of the index, limited by the real maximum.
func (h *Histogram) Quantile(p float64) int64 {
	if h.total == 0 {
		return 0
	}
	// The small offset keeps the float error of p*total (for example 0.999*6000) from adding 1 to an exact rank.
	rank := max(int64(math.Ceil(p*float64(h.total)-1e-9)), 1)
	var seen int64
	for i, c := range h.counts {
		seen += c
		if seen >= rank {
			_, high := histRange(i)
			return min(high, h.max)
		}
	}
	return h.max
}

// Latency returns the percentiles of h in milliseconds.
func (h *Histogram) Latency() Latency {
	if h.total == 0 {
		return Latency{}
	}
	return Latency{
		P50:  ms(time.Duration(h.Quantile(0.50))),
		P90:  ms(time.Duration(h.Quantile(0.90))),
		P99:  ms(time.Duration(h.Quantile(0.99))),
		P999: ms(time.Duration(h.Quantile(0.999))),
		Max:  ms(time.Duration(h.max)),
		Mean: ms(time.Duration(h.sum / h.total)),
	}
}

// HistJSON is the JSON form of a histogram. Counts holds [index, count] pairs for the
// indexes that are not empty, in index order. See the layout at the top of hist.go.
type HistJSON struct {
	Unit      string     `json:"unit"`
	SigDigits int        `json:"sig_digits"`
	Total     int64      `json:"total"`
	SumNS     int64      `json:"sum_ns"`
	MaxNS     int64      `json:"max_ns"`
	Counts    [][2]int64 `json:"counts"`
}

// JSON returns the JSON form of h.
func (h *Histogram) JSON() HistJSON {
	out := HistJSON{Unit: "ns", SigDigits: 3, Total: h.total, SumNS: h.sum, MaxNS: h.max, Counts: [][2]int64{}}
	for i, c := range h.counts {
		if c != 0 {
			out.Counts = append(out.Counts, [2]int64{int64(i), c})
		}
	}
	return out
}

// HistogramFromJSON rebuilds a histogram. The runner of the repeats can use it in Go. It
// returns an error with a Try: line when an index is out of range.
func HistogramFromJSON(j HistJSON) (*Histogram, error) {
	h := NewHistogram()
	for _, pair := range j.Counts {
		if pair[0] < 0 || pair[0] >= histSize || pair[1] < 0 {
			return nil, fmt.Errorf("loadgen: histogram pair [%d, %d] is out of range\nTry: use the histogram of the same loadgen version", pair[0], pair[1])
		}
		h.counts[pair[0]] += pair[1]
	}
	h.total, h.sum, h.max = j.Total, j.SumNS, j.MaxNS
	return h, nil
}

// shardedHist spreads the Record calls of many workers over a few histograms, so the
// workers do not contend on the same cache lines.
type shardedHist struct{ shards [histShards]*Histogram }

func newShardedHist() *shardedHist {
	s := &shardedHist{}
	for i := range s.shards {
		s.shards[i] = NewHistogram()
	}
	return s
}

func (s *shardedHist) Record(shard int, ns int64) { s.shards[shard%histShards].Record(ns) }

func (s *shardedHist) Merge() *Histogram {
	out := NewHistogram()
	for _, h := range s.shards {
		out.Merge(h)
	}
	return out
}

// percentiles returns the nearest-rank percentiles of xs in milliseconds, through a
// histogram. It does not change xs.
func percentiles(xs []time.Duration) Latency {
	h := NewHistogram()
	for _, x := range xs {
		h.Record(int64(x))
	}
	return h.Latency()
}

func ms(d time.Duration) float64 { return round(float64(d)/float64(time.Millisecond), 3) }

func round(x float64, digits int) float64 {
	p := math.Pow(10, float64(digits))
	return math.Round(x*p) / p
}
