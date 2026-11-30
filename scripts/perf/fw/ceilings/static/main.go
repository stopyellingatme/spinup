// Command static is the plain Go peer of the ceiling measure (ADR 0042 section 12, issue 83).
//
// It answers two routes with a fixed body and does nothing else:
//
//	GET /w1  a body of at most 64 bytes (the size of the W1 health check)
//	GET /w2  a body of 16,400 bytes (the size of the W2 list)
//
// The bodies are built once at the start. A handler writes them with a Content-Length header.
// There is no logging in the request path, no SQL, and no middleware. The program uses the Go
// standard library only. The ceiling program builds it as a static linux/arm64 binary and
// puts it in a FROM scratch image.
//
// Usage:
//
//	static [-addr :8080] [-w2-bytes 16400]
//
// At the start the program prints one line: "listening on <addr> gomaxprocs=<n> w1=<n> w2=<n>".
// The ceiling program reads this line to check the number of threads (GOMAXPROCS).
package main

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"time"
)

const (
	// W1Bytes is the size of the body of GET /w1. It stays under the limit of 64 bytes.
	W1Bytes = 16
	// DefaultW2Bytes is the size of the body of GET /w2 (the W2 size of ADR 0042).
	DefaultW2Bytes = 16400
	maxW2Bytes     = 1 << 20
)

// body returns a JSON object of exactly n bytes. The padding is a string of the letter x.
func body(n int) []byte {
	const head, tail = `{"pad":"`, `"}`
	if n < len(head)+len(tail) {
		n = len(head) + len(tail)
	}
	out := make([]byte, 0, n)
	out = append(out, head...)
	for len(out) < n-len(tail) {
		out = append(out, 'x')
	}
	return append(out, tail...)
}

// w1Body is the body of GET /w1.
func w1Body() []byte {
	b := body(W1Bytes)
	copy(b[len(`{"pad":"`):], "ok")
	return b
}

// handler serves the two routes. Any other path gets 404, and any other method gets 405.
func handler(w1, w2 []byte) http.Handler {
	routes := map[string][]byte{"/w1": w1, "/w2": w2}
	lengths := map[string]string{"/w1": strconv.Itoa(len(w1)), "/w2": strconv.Itoa(len(w2))}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "application/json")
		h.Set("Content-Length", lengths[r.URL.Path])
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(payload)
	})
}

func main() {
	addr := flag.String("addr", ":8080", "the listen address")
	w2Bytes := flag.Int("w2-bytes", DefaultW2Bytes, "the size of the body of GET /w2 in bytes")
	flag.Parse()
	if *w2Bytes < 16 || *w2Bytes > maxW2Bytes {
		fmt.Fprintf(os.Stderr, "static: -w2-bytes is %d, and it must be from 16 to %d\nTry: -w2-bytes 16400\n", *w2Bytes, maxW2Bytes)
		os.Exit(2)
	}
	w1, w2 := w1Body(), body(*w2Bytes)
	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler(w1, w2),
		ReadHeaderTimeout: 10 * time.Second,
	}
	fmt.Printf("listening on %s gomaxprocs=%d w1=%d w2=%d\n", *addr, runtime.GOMAXPROCS(0), len(w1), len(w2))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(os.Stderr, "static: the server stopped: %v\nTry: check that the port %s is free\n", err, *addr)
		os.Exit(1)
	}
}
