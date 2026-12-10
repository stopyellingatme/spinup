// Package devfakes serves the vendor fakes of an app from one loopback listener in dev
// (ADR 0046 section 5). The app owns one small program, api/cmd/fakes/main.go, that lists
// its fakes and calls [Main]. spinup dev starts that program as the process fakes.
//
// The program of the API imports no fake, so a fake cannot run in a production binary.
// A fake keeps its state in memory. Each start gives an empty fake.
package devfakes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"syscall"
	"time"
)

// Fake is one vendor fake.
type Fake struct {
	// Name is the path prefix, for example "retell".
	Name string
	// Handler serves the API of the vendor. It sees each path with the prefix removed.
	Handler http.Handler
}

// validName is the form of a path prefix.
var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// shutdownWait is the time that Serve gives open requests after the context ends.
const shutdownWait = 5 * time.Second

// Serve serves each fake under /<name>/ on addr until ctx ends. addr must be a loopback address.
func Serve(ctx context.Context, addr string, fakes ...Fake) error {
	if err := checkAddr(addr); err != nil {
		return err
	}
	mux, err := newMux(fakes)
	if err != nil {
		return err
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("devfakes: listen on %s: %w\nTry: stop the program that uses the port, or start spinup dev again to get another port", addr, err)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		return fmt.Errorf("devfakes: serve on %s: %w\nTry: start spinup dev again", addr, err)
	case <-ctx.Done():
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownWait)
	defer cancel()
	if err := server.Shutdown(stopCtx); err != nil {
		_ = server.Close()
	}
	if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("devfakes: serve on %s: %w\nTry: start spinup dev again", addr, err)
	}
	return nil
}

// Main is the body of the dev program. It reads SPINUP_ENV and SPINUP_DEV_FAKES_ADDR, and it calls Serve.
// It exits with an error when SPINUP_ENV is not dev.
func Main(fakes ...Fake) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Getenv, os.Stderr, fakes)
	stop()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run is the testable body of Main. getenv reads one variable.
func run(ctx context.Context, getenv func(string) string, out io.Writer, fakes []Fake) error {
	if env := getenv("SPINUP_ENV"); env != "dev" {
		return fmt.Errorf("devfakes: SPINUP_ENV is %q, and the fakes run only in dev\nTry: start the fakes with spinup dev, or set SPINUP_ENV=dev", env)
	}
	addr := getenv("SPINUP_DEV_FAKES_ADDR")
	if addr == "" {
		return errors.New("devfakes: SPINUP_DEV_FAKES_ADDR is empty, so the fakes have no address\nTry: start the fakes with spinup dev, or set SPINUP_DEV_FAKES_ADDR=127.0.0.1:8089")
	}
	if err := checkAddr(addr); err != nil {
		return err
	}
	for _, f := range fakes {
		_, _ = fmt.Fprintf(out, "fake %s on http://%s/%s\n", f.Name, addr, f.Name)
	}
	return Serve(ctx, addr, fakes...)
}

// checkAddr accepts a host and a port where the host is localhost or a loopback IP.
func checkAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return fmt.Errorf("devfakes: the address %q is not a host and a port\nTry: use an address such as 127.0.0.1:8089", addr)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("devfakes: the address %q is not a loopback address, and a fake must not serve another machine\nTry: use an address such as 127.0.0.1:8089", addr)
}

// newMux mounts each fake under /<name>/ with the prefix removed.
func newMux(fakes []Fake) (*http.ServeMux, error) {
	if len(fakes) == 0 {
		return nil, errors.New("devfakes: no fake to serve\nTry: pass at least one devfakes.Fake to devfakes.Main")
	}
	mux := http.NewServeMux()
	seen := map[string]bool{}
	for _, f := range fakes {
		if !validName.MatchString(f.Name) {
			return nil, fmt.Errorf("devfakes: the fake name %q is not valid, because a name is one path segment\nTry: use lowercase letters, digits, hyphens, and underscores, for example retell", f.Name)
		}
		if seen[f.Name] {
			return nil, fmt.Errorf("devfakes: the fake %q is listed twice, so its prefix is not unique\nTry: list each fake once", f.Name)
		}
		if f.Handler == nil {
			return nil, fmt.Errorf("devfakes: the fake %q has no handler\nTry: set Fake.Handler, for example to the Handler of the fake", f.Name)
		}
		seen[f.Name] = true
		mux.Handle("/"+f.Name+"/", http.StripPrefix("/"+f.Name, f.Handler))
	}
	return mux, nil
}
