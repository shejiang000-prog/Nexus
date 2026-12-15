package transport

import (
	"context"
	"errors"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestSharedReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var dials, closed atomic.Int32
		old := &transportLane{kind: "h3", usable: func() bool { return false }, close: func() { closed.Add(1) }}
		next := &transportLane{kind: "h3", usable: func() bool { return true }, close: func() {}}
		s := &selector{ctx: t.Context(), mode: "h3", lane: old, events: make(chan string, 1)}
		s.dial = func(ctx context.Context, kind string) (*transportLane, error) {
			n := dials.Add(1)
			time.Sleep(200 * time.Millisecond)
			if n == 1 {
				return nil, errors.New("offline")
			}
			return next, nil
		}
		c := &Client{s: s}
		failures := make(chan error, 32)
		for range cap(failures) {
			go func() { _, err := c.acquire(t.Context(), false); failures <- err }()
		}
		synctest.Wait()
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()
		_, err := c.DialTCP(ctx, "destination.test:443", nil)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 30*time.Millisecond || s.current() != old {
			t.Fatal("waiter blocked by redial", err)
		}
		for range cap(failures) {
			if <-failures == nil {
				t.Fatal("expected shared failure")
			}
		}
		if _, err = c.acquire(t.Context(), false); err == nil || dials.Load() != 1 {
			t.Fatal("missing backoff")
		}
		time.Sleep(250 * time.Millisecond)
		l, err := c.acquire(t.Context(), false)
		synctest.Wait()
		if err != nil || l != next || dials.Load() != 2 || closed.Load() != 1 || old.active.Load() != 0 {
			t.Fatal("failed recovery", err)
		}
	})
}

func TestReconnectionDoesNotOverwriteSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var closed atomic.Bool
		old := &transportLane{usable: func() bool { return false }}
		winner := &transportLane{kind: "h2", usable: func() bool { return true }}
		s := &selector{ctx: t.Context(), mode: "h3", lane: old, events: make(chan string, 1)}
		s.dial = func(context.Context, string) (*transportLane, error) {
			time.Sleep(time.Second)
			return &transportLane{close: func() { closed.Store(true) }}, nil
		}
		result := make(chan *transportLane, 1)
		go func() { l, _ := (&Client{s: s}).acquire(t.Context(), false); result <- l }()
		synctest.Wait()
		if !s.set(old, winner) || <-result != winner || !closed.Load() {
			t.Fatal("lost selector switch or leaked dial")
		}
	})
}

func TestStaggeredEndpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ips := []netip.Addr{netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("2001:db8::2"), netip.MustParseAddr("192.0.2.1")}
		cfg := Config{Endpoint: "node.test:443", Resolve: func(context.Context, string) ([]netip.Addr, error) { return ips, nil }}
		start := time.Now()
		var cancelled atomic.Bool
		winner := &transportLane{kind: "h3", close: func() {}}
		got, err := dialEndpoint(t.Context(), cfg, func(ctx context.Context, p netip.AddrPort) (*transportLane, error) {
			if p.Addr() == ips[0] {
				<-ctx.Done()
				cancelled.Store(true)
				return nil, ctx.Err()
			}
			if p.Addr() != ips[2] {
				return nil, errors.New("same family")
			}
			return winner, nil
		})
		synctest.Wait()
		if err != nil || got != winner || !cancelled.Load() || time.Since(start) != 200*time.Millisecond || !ips[1].Is6() {
			t.Fatal("failed alternate family", err)
		}
		var count atomic.Int32
		_, err = dialEndpoint(t.Context(), cfg, func(context.Context, netip.AddrPort) (*transportLane, error) {
			count.Add(1)
			return nil, &Error{Certificate, errors.New("mismatch")}
		})
		if !terminalDialError(err) || count.Load() != 1 {
			t.Fatal("retried terminal error")
		}
	})
}
