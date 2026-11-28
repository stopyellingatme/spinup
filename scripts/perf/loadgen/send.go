package main

import (
	"bytes"
	"context"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"time"
)

// Failure kinds of one response. The zero value means no failure.
const (
	failNone   = iota
	failStatus // the status is not the expected status
	failBody   // the body does not contain -expect-body
	failExpect // the status, the length, or the CRC differs from the line of -expect-file
)

// Response framing kinds.
const (
	framingLength  = iota // Content-Length is set
	framingChunked        // Transfer-Encoding: chunked
	framingOther          // the body ends when the server closes the connection
)

// outcome is the result of one request.
type outcome struct {
	code      int
	bytes     int64
	ttfb      time.Duration // the time until the response headers arrive
	err       error
	fail      int
	failText  string
	framing   int
	closeResp bool // the response says Connection: close, and the framing does not already show the close
}

// sender sends the request with the sequence number idx and reads the whole response.
type sender func(idx int64) outcome

// senderFactory returns one sender for one worker. A sender is not safe for concurrent use.
type senderFactory func(ctx context.Context) sender

// newSenderFactory returns the factory of real HTTP senders. Each sender reuses one request
// and one read buffer. The sender picks the cookie with idx modulo the cookie count.
func newSenderFactory(client *http.Client, cfg Config) senderFactory {
	cookies := make([][]string, len(cfg.Cookies))
	for i, c := range cfg.Cookies {
		cookies[i] = []string{c}
	}
	return func(ctx context.Context) sender {
		req, err := http.NewRequestWithContext(ctx, cfg.Method, cfg.URL, nil)
		if err != nil {
			return func(int64) outcome { return outcome{err: err} }
		}
		for name, values := range cfg.Headers {
			for _, value := range values {
				req.Header.Add(name, value)
			}
		}
		if cfg.Body != nil {
			req.ContentLength = int64(len(cfg.Body))
			if req.Header.Get("Content-Type") == "" {
				req.Header.Set("Content-Type", "application/json")
			}
		}
		buf := make([]byte, 32*1024)
		sum := crc32.NewIEEE()
		return func(idx int64) outcome {
			var want Expectation
			if len(cookies) > 0 {
				req.Header["Cookie"] = cookies[idx%int64(len(cookies))]
				if len(cfg.Expects) > 0 {
					want = cfg.Expects[idx%int64(len(cfg.Expects))]
				}
			}
			if cfg.Body != nil {
				req.Body = io.NopCloser(bytes.NewReader(cfg.Body))
			}
			start := time.Now()
			resp, err := client.Do(req)
			if err != nil {
				return outcome{err: err}
			}
			out := outcome{code: resp.StatusCode, ttfb: time.Since(start)}
			switch {
			case resp.ContentLength >= 0:
				out.framing = framingLength
			case len(resp.TransferEncoding) > 0 && resp.TransferEncoding[0] == "chunked":
				out.framing = framingChunked
			default:
				out.framing = framingOther
			}
			out.closeResp = resp.Close && out.framing != framingOther
			var body []byte
			var n int64
			var rerr error
			sum.Reset()
			switch {
			case cfg.ExpectBody != "":
				body, rerr = io.ReadAll(resp.Body)
				n = int64(len(body))
				_, _ = sum.Write(body)
			case len(cfg.Expects) > 0:
				n, rerr = io.CopyBuffer(sum, resp.Body, buf)
			default:
				n, rerr = io.CopyBuffer(io.Discard, resp.Body, buf)
			}
			cerr := resp.Body.Close()
			if rerr == nil {
				rerr = cerr
			}
			out.bytes, out.err = n, rerr
			if rerr != nil {
				return out
			}
			if len(cfg.Expects) > 0 {
				if got := sum.Sum32(); out.code != want.Status || n != want.Length || got != want.CRC {
					out.fail = failExpect
					out.failText = fmt.Sprintf("cookie %d: got status %d, length %d, crc %08x, expected status %d, length %d, crc %08x",
						idx%int64(len(cfg.Expects)), out.code, n, got, want.Status, want.Length, want.CRC)
				}
			} else if out.code != cfg.Expect {
				out.fail = failStatus
				out.failText = fmt.Sprintf("status %d, expected %d", out.code, cfg.Expect)
			}
			if out.fail == failNone && cfg.ExpectBody != "" && !bytes.Contains(body, []byte(cfg.ExpectBody)) {
				out.fail = failBody
				out.failText = fmt.Sprintf("response body does not contain %q", cfg.ExpectBody)
			}
			return out
		}
	}
}
