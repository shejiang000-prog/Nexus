package transport

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestHealthyProbeBudget(t *testing.T) {
	const duration = 10 * time.Minute
	for _, android := range []bool{false, true} {
		for _, traffic := range []struct {
			name     string
			bytes    uint64
			interval time.Duration
		}{
			{"idle", 0, time.Second},
			{"sparse-read", 300, time.Second},
			{"24kbit", 300, 100 * time.Millisecond},
			{"240kbit", 3000, 100 * time.Millisecond},
			{"2Mbit", 25000, 100 * time.Millisecond},
			{"upload", 3000, time.Second},
			{"changing-rate", 25000, 100 * time.Millisecond},
		} {
			t.Run(fmt.Sprintf("android=%t/%s", android, traffic.name), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					var received atomic.Uint64
					var gets, heads, dials atomic.Int32
					check := func(req *http.Request) (*http.Response, error) {
						time.Sleep(50 * time.Millisecond)
						resp := &http.Response{StatusCode: 200, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: http.NoBody}
						if req.Method == http.MethodHead {
							heads.Add(1)
						} else {
							gets.Add(1)
							resp.ContentLength = 32768
							resp.Body = io.NopCloser(bytes.NewReader(make([]byte, 32768)))
						}
						return resp, nil
					}
					h3 := &transportLane{kind: "h3", health: "https://node.test/health", close: func() {},
						stats: received.Load, srtt: func() time.Duration { return 50 * time.Millisecond },
						round: func(req *http.Request) (*http.Response, error) {
							resp, err := check(req)
							received.Add(uint64(resp.ContentLength) + 128)
							return resp, err
						}}
					h3.active.Store(1) // includes an open stream with no I/O in the idle case
					h3.business()
					s := selector{ctx: ctx, lane: h3, androidVPN: android, events: make(chan string, 1)}
					if android {
						s.wake = make(chan struct{}, 1)
						h3.wake = s.wake
					}
					s.dial = func(_ context.Context, kind string) (*transportLane, error) {
						dials.Add(1)
						time.Sleep(60 * time.Millisecond)
						return &transportLane{kind: kind, health: h3.health, close: func() {},
							usable: func() bool { return true }, round: check}, nil
					}
					start := time.Now()
					trafficDone := make(chan struct{})
					if traffic.bytes > 0 {
						go func() {
							defer close(trafficDone)
							tick := time.NewTicker(traffic.interval)
							defer tick.Stop()
							for {
								select {
								case <-ctx.Done():
									return
								case now := <-tick.C:
									if traffic.name == "upload" {
										h3.submit()
										time.Sleep(50 * time.Millisecond)
										received.Add(60) // only a QUIC ACK returns
										continue
									}
									n := traffic.bytes
									if traffic.name == "changing-rate" && now.Sub(start)%(8*time.Second) < 4*time.Second {
										n = 1 << 20
									}
									received.Add(n)
									// Same order as stream.Read: the stall and its time, then the bytes.
									h3.stalledReads.Add(1) // paced origins make Read wait on healthy paths
									h3.business()
									h3.delivered.Add(n)
								}
							}
						}()
					} else {
						close(trafficDone)
					}
					done := make(chan struct{})
					go func() { s.watch(); close(done) }()
					time.Sleep(duration)
					cancel()
					<-done
					<-trafficDone
					if s.current() != h3 {
						t.Fatal("healthy H3 was replaced")
					}
					if traffic.name != "changing-rate" {
						if gets.Load()+heads.Load()+dials.Load() != 0 {
							t.Fatalf("steady traffic triggered %d GETs, %d HEADs, %d dials", gets.Load(), heads.Load(), dials.Load())
						}
					} else {
						// Charge headers, ACKs and a TLS handshake in addition to the bodies.
						budget := gets.Load()*(32768+2048) + heads.Load()*1024 + dials.Load()*8192
						if gets.Load() == 0 || gets.Load() > 4 || budget > 1_000_000/6 {
							t.Fatalf("rate changes triggered %d GETs, %d HEADs, %d dials (%d bytes)", gets.Load(), heads.Load(), dials.Load(), budget)
						}
					}
				})
			})
		}
	}
}
