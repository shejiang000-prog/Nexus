package transport

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// An established download can keep waiting on Read after the last packet.
// No application write or new CONNECT is available to trigger failover.
func TestSilentDownloadStall(t *testing.T) {
	for _, android := range []bool{false, true} {
		for _, tc := range []struct {
			name             string
			chunk            int
			ticksBeforeBlock int
		}{
			{"5k", 5000, 200}, {"50k", 50000, 200}, {"fast-finish", 500000, 0}, {"short", 5000, 8},
			{"cadence", 300, 3}, {"cadence-1.5s", 300, 20}, {"retry", 5000, 8},
		} {
			t.Run(fmt.Sprintf("android=%t/%s", android, tc.name), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					const rtt = 180 * time.Millisecond
					var received atomic.Uint64
					var blocked atomic.Bool
					var h3Heads, h2Heads, dials atomic.Int32
					reply := func(req *http.Request) *http.Response {
						if req.Method != http.MethodHead || req.Header.Get("Proxy-Authorization") != "test-proof" {
							t.Errorf("expected an authenticated HEAD, got %s", req.Method)
						}
						time.Sleep(rtt)
						return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody,
							Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}}
					}
					h3 := &transportLane{kind: "h3", health: "https://node.test/health", proof: "test-proof",
						srtt: func() time.Duration { return rtt }, minRTT: func() time.Duration { return rtt },
						stats: received.Load, close: func() {},
						round: func(req *http.Request) (*http.Response, error) {
							h3Heads.Add(1)
							resp := reply(req)
							if blocked.Load() {
								<-req.Context().Done()
								return nil, req.Context().Err()
							}
							received.Add(128)
							return resp, nil
						}}
					h3.active.Store(1)
					s := selector{ctx: ctx, lane: h3, androidVPN: android, events: make(chan string, 1)}
					if android {
						s.wake = make(chan struct{}, 1)
						h3.wake = s.wake
					}
					s.dial = func(_ context.Context, kind string) (*transportLane, error) {
						if dials.Add(1) == 1 && tc.name == "retry" {
							return nil, io.ErrUnexpectedEOF
						}
						time.Sleep(2 * rtt)
						return &transportLane{kind: kind, health: h3.health, proof: "test-proof", close: func() {},
							usable: func() bool { return true }, round: func(req *http.Request) (*http.Response, error) {
								h2Heads.Add(1)
								return reply(req), nil
							}}, nil
					}
					h3.business()
					done := make(chan struct{})
					go func() { s.watch(); close(done) }()
					defer func() { cancel(); <-done }()
					reader, writer := io.Pipe()
					defer reader.Close()
					conn := stream{l: h3, in: reader, out: writer}
					readDone := make(chan struct{})
					go func() {
						defer close(readDone)
						buf := make([]byte, tc.chunk)
						for {
							if _, err := conn.Read(buf); err != nil {
								return
							}
						}
					}()
					defer func() { writer.Close(); <-readDone }()
					payload := make([]byte, tc.chunk)
					download := func(ticks int) {
						for range ticks {
							time.Sleep(100 * time.Millisecond)
							received.Add(uint64(tc.chunk))
							if _, err := writer.Write(payload); err != nil {
								t.Fatal(err)
							}
						}
					}
					// Stop a fast transfer partway through a sampling window.
					// A partial last window alone does not mean that the path slowed.
					time.Sleep(50 * time.Millisecond)
					if tc.name == "5k" || tc.name == "50k" || tc.name == "fast-finish" {
						download(200)
						time.Sleep(230 * time.Millisecond)
						if n := h3Heads.Load(); n != 0 {
							t.Fatalf("steady download triggered %d H3 checks", n)
						}
						time.Sleep(10 * time.Minute)
						if s.current() != h3 || h3Heads.Load() > 1 || dials.Load() != 0 {
							t.Fatalf("healthy pause: %d H3 checks, %d standby dials", h3Heads.Load(), dials.Load())
						}
						if tc.name == "fast-finish" {
							return
						}
					}
					if tc.name != "short" && tc.name != "retry" {
						// Repeated page-sized bursts must also fit the 10-minute budget.
						repeats, ticks, pause := 150, 20, 2*time.Second
						if tc.name == "cadence" {
							repeats, ticks, pause = 600, 3, 700*time.Millisecond
						} else if tc.name == "cadence-1.5s" {
							repeats, ticks, pause = 400, 3, 1200*time.Millisecond
						}
						baselineHeads := h3Heads.Load()
						for range repeats {
							download(ticks)
							atPause := h3Heads.Load()
							time.Sleep(pause)
							if h3Heads.Load()-atPause > 1 {
								t.Fatal("repeated H3 check during one healthy pause")
							}
						}
						heads := h3Heads.Load() - baselineHeads
						if heads*1024 > 1_000_000/6 || s.current() != h3 || dials.Load() != 0 {
							t.Fatalf("healthy bursts: %d H3 checks, %d standby dials", heads, dials.Load())
						}
					}
					download(tc.ticksBeforeBlock)
					before := h3Heads.Load()
					blocked.Store(true)
					deadline := 2500 * time.Millisecond
					if tc.name == "retry" {
						deadline += 11 * time.Second
					}
					select {
					case kind := <-s.events:
						if kind != "h2" || h3Heads.Load() <= before || h2Heads.Load() == 0 {
							t.Fatalf("selected %s without checking both carriers", kind)
						}
					case <-time.After(deadline):
						t.Fatalf("silent downstream did not select H2 within %s", deadline)
					}
				})
			})
		}
	}
}
