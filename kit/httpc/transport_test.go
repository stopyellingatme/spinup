package httpc_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/httpc"
)

func TestStandardTransportReplay(t *testing.T) {
	for _, tc := range []struct {
		method string
		key    bool
		want   int
	}{
		{http.MethodPost, false, 1}, {http.MethodPost, true, 2}, {http.MethodGet, false, 2},
	} {
		t.Run(fmt.Sprintf("%s/key=%t", tc.method, tc.key), func(t *testing.T) {
			var dials, arrivals atomic.Int32
			var servers sync.WaitGroup
			transport := &http.Transport{DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
				client, server := net.Pipe()
				_ = client.SetDeadline(time.Now().Add(5 * time.Second))
				_ = server.SetDeadline(time.Now().Add(5 * time.Second))
				first := dials.Add(1) == 1
				servers.Add(1)
				go func() {
					defer servers.Done()
					defer func() { _ = server.Close() }()
					reader := bufio.NewReader(server)
					for sequence := 0; ; sequence++ {
						req, err := http.ReadRequest(reader)
						if err != nil {
							if !errors.Is(err, io.EOF) {
								t.Error(err)
							}
							return
						}
						body, err := io.ReadAll(req.Body)
						_ = req.Body.Close()
						if err != nil {
							t.Error(err)
							return
						}
						warm := first && sequence == 0
						if !warm {
							arrivals.Add(1)
							if req.Method != tc.method || (tc.method == http.MethodPost && string(body) != `{"value":1}`) {
								t.Errorf("request = %s %s", req.Method, body)
							}
							if (req.Header.Get("Idempotency-Key") != "") != tc.key {
								t.Error("idempotency header changed")
							}
						}
						if first && !warm {
							return
						}
						if _, err := io.WriteString(server, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"); err != nil {
							t.Error(err)
							return
						}
					}
				}()
				return client, nil
			}}
			t.Cleanup(func() { transport.CloseIdleConnections(); servers.Wait() })
			c := newClient(t, httpc.Options{BaseURL: "http://localhost", Transport: transport, Timeout: 3 * time.Second})
			if _, err := c.Do(context.Background(), httpc.Request{Method: http.MethodGet, Path: "/warm"}); err != nil {
				t.Fatal(err)
			}
			req := httpc.Request{Method: tc.method, Path: "/items"}
			if tc.method == http.MethodPost {
				req.Body = []byte(`{"value":1}`)
			}
			if tc.key {
				req.Header = http.Header{"Idempotency-Key": {"operation-1"}}
			}
			res, err := c.Do(context.Background(), req)
			if int(arrivals.Load()) != tc.want {
				t.Fatalf("arrivals = %d, want %d, error = %v", arrivals.Load(), tc.want, err)
			}
			if tc.want == 1 {
				if err == nil {
					t.Fatal("POST succeeded after the connection failed")
				}
			} else if err != nil || res.Status != http.StatusOK {
				t.Fatalf("response = %v, error = %v", res, err)
			}
		})
	}
}
