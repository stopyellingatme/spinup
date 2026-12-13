package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// heldWriteConn holds the writer after the peer receives the request.
// The response can finish before the writer reports success to the transport.
type heldWriteConn struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func (c *heldWriteConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err == nil {
		<-c.closed
	}
	return n, err
}

func (c *heldWriteConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// TestConnectionCountersWriteCompletionTimeout forces the write completion wait in
// Go 1.27.5's persistConn.wroteRequest to expire. The peer keeps the connection open.
// The transport closes it after 50 ms, although the response body reaches EOF.
func TestConnectionCountersWriteCompletionTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cfg := Config{URL: "http://test/", Concurrency: 1, Requests: 2,
		Expect: http.StatusOK, Timeout: 5 * time.Second}.withDefaults()
	stats := new(connStats)
	tr := newTransport(cfg, stats)
	var peers sync.WaitGroup
	t.Cleanup(func() {
		tr.CloseIdleConnections()
		peers.Wait()
	})
	closed := make(chan struct{})
	var dials atomic.Int64
	dialer := &countedDialer{stats: stats, next: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		peers.Go(func() {
			defer server.Close()
			r := bufio.NewReader(server)
			for {
				req, err := http.ReadRequest(r)
				if err != nil {
					return
				}
				_, _ = io.Copy(io.Discard, req.Body)
				_ = req.Body.Close()
				if _, err := io.WriteString(server, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"); err != nil {
					return
				}
			}
		})
		if dials.Add(1) == 1 {
			return &heldWriteConn{Conn: client, closed: closed}, nil
		}
		return client, nil
	}}
	tr.DialContext = dialer.DialContext
	client := &http.Client{Transport: tr, Timeout: cfg.Timeout}
	factory := newSenderFactory(client, cfg)
	res := execute(ctx, cfg, func(ctx context.Context) sender {
		send := factory(ctx)
		return func(idx int64) outcome {
			out := send(idx)
			if idx == 0 {
				// Wait for the close before the next dial, so the peak stays at one.
				select {
				case <-closed:
				case <-ctx.Done():
				}
			}
			return out
		}
	}, stats)
	if res.Requests != 2 || res.Errors != 0 || res.WindowFailed || res.Bytes != 4 || res.Framing.ContentLength != 2 {
		t.Fatalf("result = %+v, want two complete responses and a good window", res)
	}
	want := ConnResult{Dials: 2, Redials: 1, ServerClosed: 0, PeakOpen: 1, ReusedRequests: 0}
	if res.Conns != want {
		t.Fatalf("connections = %+v, want %+v after one client close", res.Conns, want)
	}
}
