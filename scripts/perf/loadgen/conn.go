package main

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"syscall"
	"time"
)

// connStats counts the connections of the transport. The dialer wrapper updates it.
type connStats struct {
	dials        atomic.Int64 // connections that the transport opened
	open         atomic.Int64 // connections that are open now
	peakOpen     atomic.Int64 // the highest value of open
	serverClosed atomic.Int64 // connections that the server closed (EOF or reset that the client did not start)
}

// connSnapshot is the state of connStats at one time.
type connSnapshot struct{ dials, open, peakOpen, serverClosed int64 }

func (s *connStats) snapshot() connSnapshot {
	return connSnapshot{s.dials.Load(), s.open.Load(), s.peakOpen.Load(), s.serverClosed.Load()}
}

// countedDialer wraps a dialer and counts dials, open connections, and closes by the server.
type countedDialer struct {
	next  func(ctx context.Context, network, addr string) (net.Conn, error)
	stats *connStats
}

func newCountedDialer(timeout time.Duration, stats *connStats) *countedDialer {
	d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	return &countedDialer{next: d.DialContext, stats: stats}
}

func (d *countedDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := d.next(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	d.stats.dials.Add(1)
	open := d.stats.open.Add(1)
	for {
		peak := d.stats.peakOpen.Load()
		if open <= peak || d.stats.peakOpen.CompareAndSwap(peak, open) {
			break
		}
	}
	return &countedConn{Conn: c, stats: d.stats}, nil
}

// countedConn counts one close by the server. It sees the end of the stream (EOF) or a
// reset before the client calls Close.
type countedConn struct {
	net.Conn
	stats  *connStats
	closed atomic.Bool // the client called Close
	ended  atomic.Bool // the server closed the connection and the count includes it
}

func (c *countedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil && !c.closed.Load() && (errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)) &&
		c.ended.CompareAndSwap(false, true) {
		c.stats.serverClosed.Add(1)
	}
	return n, err
}

func (c *countedConn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		c.stats.open.Add(-1)
	}
	return c.Conn.Close()
}
