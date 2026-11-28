package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestAutoColdStart(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		s := selector{ctx: t.Context(), mode: "auto", dial: func(ctx context.Context, kind string) (*transportLane, error) {
			if blocked && kind == "h3" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return &transportLane{kind: kind, close: func() {}}, nil
		}}
		start := time.Now()
		lane, err := s.initial()
		if err != nil || (lane.kind == "h2") != blocked || time.Since(start) > 3*time.Second {
			t.Fatalf("blocked=%t selected=%v err=%v", blocked, lane, err)
		}
	}
}

func TestAndroidColdPreference(t *testing.T) {
	for _, tc := range []struct {
		name          string
		android       bool
		h2, hello, h3 int
		want          string
		ready         int
	}{
		{"blocked WAN", true, 850, 0, 0, "h2", 850},
		{"late fast H3", true, 30, 180, 215, "h3", 215},
		{"progressing WAN", true, 850, 400, 1000, "h3", 1000},
		{"stalled after hello", true, 850, 400, 0, "h2", 1100},
		{"blocked desktop", false, 850, 0, 0, "h2", 1100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var closed atomic.Int32
				s := selector{ctx: t.Context(), mode: "auto", androidVPN: tc.android}
				s.dial = func(ctx context.Context, kind string) (*transportLane, error) {
					finish := tc.h2
					if kind == "h3" {
						if tc.hello > 0 {
							time.Sleep(time.Duration(tc.hello) * time.Millisecond)
							ctx.Value(coldH3ProgressKey{}).(*atomic.Bool).Store(true)
						}
						if tc.h3 == 0 {
							<-ctx.Done()
							return nil, ctx.Err()
						}
						finish = tc.h3 - tc.hello
					}
					time.Sleep(time.Duration(finish) * time.Millisecond)
					return &transportLane{kind: kind, close: func() { closed.Add(1) }}, nil
				}
				lane, err := s.initial()
				if err != nil || lane == nil || lane.kind != tc.want || time.Since(start) != time.Duration(tc.ready)*time.Millisecond {
					t.Fatalf("selected %v at %v: %v", lane, time.Since(start), err)
				}
				synctest.Wait()
				if tc.want == "h3" && closed.Load() != 1 {
					t.Fatal("unused H2 was not closed")
				}
			})
		})
	}
}

func TestAndroidOneWayH3Failure(t *testing.T) {
	for _, scenario := range []string{"control-only", "second-head-succeeds", "business-reply", "reply-during-selection"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				answer := func() *http.Response {
					return &http.Response{StatusCode: 200, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: http.NoBody}
				}
				var receipts atomic.Uint64
				var oldClosed atomic.Bool
				h3 := &transportLane{kind: "h3", health: "https://node.test/health.bin", stats: receipts.Load, close: func() { oldClosed.Store(true) }}
				h3.active.Store(1)
				h3.opening.Store(1)
				var attempts atomic.Int32
				started := time.Now()
				var firstAt, secondAt atomic.Int64
				h3.round = func(r *http.Request) (*http.Response, error) {
					if r.Method != http.MethodHead {
						t.Error("expected a new authenticated round trip")
					}
					if attempts.Add(1) == 1 {
						firstAt.Store(int64(time.Since(started)))
					} else {
						secondAt.Store(int64(time.Since(started)))
						switch scenario {
						case "second-head-succeeds":
							return answer(), nil
						case "business-reply":
							h3.delivered.Add(1)
						}
					}
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
				go func() {
					for {
						select {
						case <-ctx.Done():
							return
						case <-time.After(200 * time.Millisecond):
							receipts.Add(80) // Old server packets still cross the one-way block.
						}
					}
				}()
				discarded := make(chan struct{}, 1)
				kept := make(chan struct{}, 1)
				testDone := ctx.Done()
				var dials atomic.Int32
				s := selector{ctx: ctx, androidVPN: true, lane: h3, events: make(chan string)}
				s.dial = func(ctx context.Context, kind string) (*transportLane, error) {
					dials.Add(1)
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(1150 * time.Millisecond):
					}
					return &transportLane{kind: kind, health: h3.health, usable: func() bool {
						select {
						case kept <- struct{}{}:
						default:
						}
						if scenario == "second-head-succeeds" || scenario == "business-reply" {
							<-testDone // Inspect this decision before another weak window starts.
						}
						return true
					},
						round: func(*http.Request) (*http.Response, error) { return answer(), nil },
						close: func() { discarded <- struct{}{} }}, nil
				}
				watched := make(chan struct{})
				go func() { s.watch(); close(watched) }()
				if scenario == "reply-during-selection" {
					// set has published the new lane but is still handing its
					// state event to the consumer. Deliver buffered old-flow data.
					end := time.Now().Add(5 * time.Second)
					for s.current() == h3 && time.Now().Before(end) {
						time.Sleep(10 * time.Millisecond)
					}
					h3.delivered.Add(1)
				}
				select {
				case <-s.events:
					if scenario != "control-only" && scenario != "reply-during-selection" {
						t.Fatalf("downgraded %s", scenario)
					}
				case <-discarded:
					t.Fatal("discarded the authenticated H2 candidate")
				case <-kept:
					if scenario != "second-head-succeeds" && scenario != "business-reply" {
						t.Fatal("kept the blocked H3 selected")
					}
				case <-time.After(5 * time.Second):
					t.Fatal("no selection decision within five seconds")
				}
				if dials.Load() != 1 || attempts.Load() != 2 {
					t.Fatalf("H2 dials=%d, H3 challenges=%d", dials.Load(), attempts.Load())
				}
				if time.Duration(firstAt.Load()) != 500*time.Millisecond || time.Duration(secondAt.Load()-firstAt.Load()) != 850*time.Millisecond {
					t.Fatalf("H3 challenge times %v and %v", time.Duration(firstAt.Load()), time.Duration(secondAt.Load()))
				}
				if scenario == "control-only" && time.Since(started) != 3050*time.Millisecond {
					t.Fatalf("independent second challenge did not use the full 1700ms: decision at %v", time.Since(started))
				}
				synctest.Wait()
				if oldClosed.Load() != (scenario == "control-only") {
					t.Fatalf("old H3 closed=%v in %s", oldClosed.Load(), scenario)
				}
				h3.active.Store(0)
				cancel()
				<-watched
				time.Sleep(time.Second) // let the retiring lane observe the closed flow
			})
		})
	}
}

func TestFirstWeakWindowRequiresActiveBusiness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := selector{ctx: ctx, androidVPN: true, wake: make(chan struct{}, 1)}
		started, finished := make(chan struct{}, 1), make(chan error, 1)
		l := &transportLane{kind: "h3", wake: s.wake, health: "https://node.test/health.bin", stats: func() uint64 { return 0 }}
		l.round = func(r *http.Request) (*http.Response, error) {
			started <- struct{}{}
			<-r.Context().Done()
			finished <- r.Context().Err()
			return nil, r.Context().Err()
		}
		s.lane = l
		s.dial = func(context.Context, string) (*transportLane, error) { return nil, errors.New("unavailable") }
		done := make(chan struct{})
		go func() { s.watch(); close(done) }()
		time.Sleep(15 * time.Second)
		if len(started) != 0 {
			t.Fatal("idle H3 probed")
		}
		l.active.Store(1)
		l.opening.Store(1)
		l.business()
		<-started
		l.active.Store(0)
		l.opening.Store(0)
		if err := <-finished; err != context.Canceled {
			t.Fatalf("idle probe not canceled: %v", err)
		}
		time.Sleep(5 * time.Second)
		if len(started) != 0 {
			t.Fatal("repeated idle challenge")
		}
		cancel()
		<-done
	})
}

func TestCertificateFailureStopsColdRace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var h2 atomic.Int32
		s := selector{ctx: t.Context(), mode: "auto", dial: func(_ context.Context, kind string) (*transportLane, error) {
			if kind == "h2" {
				h2.Add(1)
				return &transportLane{kind: kind, close: func() {}}, nil
			}
			return nil, &Error{Certificate, errors.New("pin mismatch")}
		}}
		lane, err := s.initial()
		var typed *Error
		if lane != nil || !errors.As(err, &typed) || typed.Code != Certificate {
			t.Fatalf("wrong result: %v", err)
		}
		time.Sleep(time.Second)
		if h2.Load() != 0 {
			t.Fatal("started H2 after H3 certificate failure")
		}
	})
}

func TestAutoBlockedAfterHealthyProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var blocked atomic.Bool
		var held atomic.Pointer[transportLane]
		var h2Closed atomic.Bool
		var acknowledge atomic.Bool
		var h2Dials, h3Dials atomic.Int32
		var received atomic.Uint64
		health := func(r *http.Request) (*http.Response, error) {
			time.Sleep(time.Millisecond)
			return &http.Response{StatusCode: 200, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: io.NopCloser(bytes.NewReader(make([]byte, 32768)))}, nil
		}
		h3 := &transportLane{kind: "h3", health: "https://node.test/health.bin", stats: received.Load, close: func() {}}
		h3.round = func(r *http.Request) (*http.Response, error) {
			if blocked.Load() {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			if r.Method == http.MethodHead {
				received.Add(128)
			} else {
				received.Add(32768)
			}
			return health(r)
		}
		h3.active.Store(1)
		h3.opening.Store(1)
		s := selector{ctx: ctx, androidVPN: true, lane: h3, events: make(chan string, 4), dial: func(ctx context.Context, kind string) (*transportLane, error) {
			if kind == "h2" {
				h2Dials.Add(1)
				// A speculative candidate may close independently of the selected one.
				candidate := &transportLane{kind: "h2", health: h3.health, round: func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodGet {
						// A reachable H2 can still miss the 32 KiB capacity deadline.
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					resp, err := health(r)
					if !acknowledge.Load() {
						resp.Header.Del("Proxy-Authentication-Info")
					}
					return resp, err
				}}
				candidate.close = func() {
					if held.Load() == candidate {
						h2Closed.Store(true)
					}
				}
				return candidate, nil
			}
			h3Dials.Add(1)
			if blocked.Load() {
				return nil, errors.New("UDP blocked")
			}
			return h3, nil
		}}
		go s.watch()
		time.Sleep(2 * time.Second)
		if h2Dials.Load() == 0 || s.current() != h3 {
			t.Fatal("healthy small stream was downgraded or was never checked")
		}

		// The very next request stalls, within the previous prebuild's cooldown.
		// It is still waiting for its CONNECT headers even if last I/O is old.
		blocked.Store(true)
		h3.submit()
		time.Sleep(3 * time.Second)
		if s.current() != h3 {
			t.Fatal("unauthenticated H2 health selected")
		}
		acknowledge.Store(true)
		select {
		case kind := <-s.events:
			if kind != "h2" {
				t.Fatalf("blocked path selected %s", kind)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("blocked path waited for speculative cooldown")
		}
		liveH2 := s.current()
		held.Store(liveH2)
		// No completed business on the new H2 lane, so its dwell must expire quietly.
		time.Sleep(31 * time.Second)
		if h3Dials.Load() != 0 {
			t.Fatalf("idle H2 probes = %d", h3Dials.Load())
		}
		blocked.Store(false)
		liveH2.business()
		liveH2.active.Store(1) // keep an old stream across recovery
		select {
		case kind := <-s.events:
			if kind != "h3" {
				t.Fatalf("recovered path selected %s", kind)
			}
		case <-time.After(31 * time.Second):
			t.Fatal("restored UDP did not recover on the next background probe")
		}
		time.Sleep(time.Second)
		if h2Closed.Load() {
			t.Fatal("held H2 stream interrupted")
		}
		liveH2.active.Store(0)
		time.Sleep(time.Second)
		if !h2Closed.Load() {
			t.Fatal("drained H2 lane left open")
		}
	})
}

func TestSlowDownloadAndIdleRecoveryOutsideAndroidVPN(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var received atomic.Uint64
		var ended atomic.Bool
		response := func(delay time.Duration) func(*http.Request) (*http.Response, error) {
			return func(*http.Request) (*http.Response, error) {
				time.Sleep(delay)
				return &http.Response{StatusCode: 200, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: io.NopCloser(bytes.NewReader(make([]byte, 32768)))}, nil
			}
		}
		h3 := &transportLane{kind: "h3", health: "https://node.test/health.bin", stats: received.Load,
			minRTT: func() time.Duration { return 5 * time.Millisecond }, srtt: func() time.Duration { return 60 * time.Millisecond },
			close: func() { ended.Store(true) }, round: response(250 * time.Millisecond)}
		h3.active.Store(1)
		h3.last.Store(time.Now().UnixNano())
		h2 := &transportLane{kind: "h2", health: h3.health, close: func() {}, usable: func() bool { return true }, round: response(time.Millisecond)}
		var h3Dials atomic.Int32
		s := selector{ctx: ctx, lane: h3, events: make(chan string, 1), dial: func(ctx context.Context, kind string) (*transportLane, error) {
			if kind == "h3" {
				h3Dials.Add(1)
				return nil, errors.New("unexpected idle probe")
			}
			return h2, nil
		}}
		go func() {
			tick := time.NewTicker(100 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					received.Add(1250) // 100 kbit/s of continuous download
					h3.delivered.Add(1250)
					h3.last.Store(time.Now().UnixNano())
				}
			}
		}()
		go s.watch()
		select {
		case kind := <-s.events:
			if kind != "h2" {
				t.Fatalf("slow download selected %s", kind)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("slow UDP with positive receive progress never switched")
		}
		time.Sleep(90 * time.Second)
		if ended.Load() || h3Dials.Load() != 0 {
			t.Fatal("live slow H3 download closed or idle H2 probed")
		}
		h3.active.Store(0)
		time.Sleep(time.Second)
		if !ended.Load() {
			t.Fatal("drained H3 did not close")
		}
	})
}

func TestHealthWithinOneClockTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := selector{ctx: t.Context()}
		for _, tc := range []struct {
			status, size int
			ok           bool
		}{
			{200, 32768, true}, {200, 32767, false}, {404, 32768, false},
		} {
			lane := &transportLane{health: "https://node.test/health.bin", round: func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: io.NopCloser(bytes.NewReader(make([]byte, tc.size)))}, nil
			}}
			if elapsed := s.capacity(lane); (elapsed > 0) != tc.ok {
				t.Fatalf("status=%d bytes=%d elapsed=%v", tc.status, tc.size, elapsed)
			}
		}
	})
}

func TestLateBusinessDuringMissingH3Headers(t *testing.T) {
	for _, tc := range []struct {
		resumed, slowerH2 bool
		bytes             uint64
	}{{false, false, 1}, {true, false, 1}, {true, false, 32768}, {true, true, 32768}} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var gets, heads, h2Objects atomic.Int32
			h3 := &transportLane{kind: "h3", health: "https://node.test/health",
				minRTT: func() time.Duration { return 5 * time.Millisecond },
				srtt:   func() time.Duration { return 50 * time.Millisecond }, close: func() {}}
			h3.stats = func() uint64 { return 50000 + h3.delivered.Load() }
			h3.delivered.Store(1) // a slow read before the first capacity sample
			h3.round = func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					gets.Add(1)
				} else {
					heads.Add(1)
				}
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			h3.active.Store(1)
			h3.business()
			s := selector{ctx: ctx, lane: h3, androidVPN: true, events: make(chan string, 1)}
			s.dial = func(context.Context, string) (*transportLane, error) {
				return &transportLane{kind: "h2", health: h3.health, close: func() {}, usable: func() bool {
					// Stop sampling after the standby decision for this request.
					h3.active.Store(0)
					return true
				}, round: func(r *http.Request) (*http.Response, error) {
					delay := 50 * time.Millisecond
					if r.Method == http.MethodGet && h2Objects.Add(1) == 2 && tc.slowerH2 {
						delay = 120 * time.Millisecond
					}
					time.Sleep(delay)
					return &http.Response{StatusCode: 200, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: io.NopCloser(bytes.NewReader(make([]byte, 32768)))}, nil
				}}, nil
			}
			done := make(chan struct{})
			go func() { s.watch(); close(done) }()
			time.Sleep(650 * time.Millisecond)
			h3.delivered.Add(tc.bytes) // bytes delivered during the first GET
			time.Sleep(300 * time.Millisecond)
			if tc.resumed {
				h3.delivered.Add(tc.bytes) // fresh business during confirmation
			}
			time.Sleep(155 * time.Millisecond)
			if tc.bytes >= 32768 {
				// Sustained delivery uses two capacity samples even when the
				// health response is queued behind rate-limited business data.
				// A 300ms H3 timeout proves four times 50ms, but not four
				// times 120ms if H2 slowed in the second sample.
				if (s.current() == h3) != tc.slowerH2 || gets.Load() != 2 || heads.Load() != 0 {
					t.Fatalf("capacity comparison: selected %s after %d GET and %d HEAD", s.current().kind, gets.Load(), heads.Load())
				}
			} else {
				if (s.current() == h3) != tc.resumed || gets.Load() != 1 || heads.Load() == 0 {
					t.Fatalf("resumed=%t, selected %s after %d GET and %d HEAD", tc.resumed, s.current().kind, gets.Load(), heads.Load())
				}
			}
			h3.active.Store(0)
			cancel()
			<-done
			time.Sleep(time.Second) // allow the old bulk flow to drain
		})
	}
}

func TestSelection(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var closed atomic.Bool
	l := &transportLane{kind: "h3", stats: func() uint64 { return 1 }}
	alt := &transportLane{kind: "h2", close: func() { closed.Store(true) }}
	s := selector{ctx: ctx, lane: l, events: make(chan string, 1), dial: func(context.Context, string) (*transportLane, error) { return alt, nil }}
	if silentForTwoWindows(l, 0, time.Now().Add(-time.Minute)) || silentForTwoWindows(l, 1, time.Now()) || !silentForTwoWindows(l, 1, time.Now().Add(-time.Minute)) {
		t.Fatal("slow versus silent")
	}
	ready, discard := s.prebuildH2()
	defer discard()
	if next := <-ready; !s.set(l, next) || s.current() != alt || <-s.events != "h2" {
		t.Fatal("handover")
	}
	if s.set(l, alt) || !closed.Load() {
		t.Fatal("late handshake")
	}
	for status, code := range map[int]Code{200: Authentication, 403: Destination, 429: Limit, 502: Destination} {
		var e *Error
		if !errors.As(l.accepted(&http.Response{StatusCode: status}), &e) || e.Code != code {
			t.Fatal(status)
		}
	}
}

func TestAndroidRecoveryActivityPowerAndBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := &selector{ctx: ctx, androidVPN: true, wake: make(chan struct{}, 1), events: make(chan string, 1)}
		l := &transportLane{kind: "h2", wake: s.wake}
		s.lane = l
		c := &Client{s: s}
		tries := make(chan time.Time, 32)
		var hold atomic.Bool
		canceled := make(chan struct{})
		s.dial = func(ctx context.Context, kind string) (*transportLane, error) {
			tries <- time.Now()
			if hold.Load() {
				<-ctx.Done()
				close(canceled)
			}
			return nil, errors.New("blocked")
		}
		go s.watch()
		time.Sleep(10 * time.Minute)
		if len(tries) != 0 {
			t.Fatal("idle connection dialed")
		}
		c.SetRecoveryAllowed(false)
		for range 8 {
			l.business()
			time.Sleep(5 * time.Second)
		}
		if len(tries) != 0 {
			t.Fatal("screen-off connection dialed")
		}
		c.SetRecoveryAllowed(true)
		// Continuous demand makes each pending retry eligible.
		for range 94 {
			l.business()
			time.Sleep(250 * time.Millisecond)
		}
		if len(tries) != 4 {
			t.Fatalf("dial count %d", len(tries))
		}
		previous := <-tries
		for i, gap := range []time.Duration{4, 8, 8} {
			current := <-tries
			delta := current.Sub(previous)
			previous = current
			if delta < gap*time.Second || delta > gap*time.Second+time.Second {
				t.Fatalf("retry %d after %v", i+1, delta)
			}
		}
		time.Sleep(10 * time.Minute)
		if len(tries) != 0 {
			t.Fatal("stale demand kept probing")
		}
		hold.Store(true)
		l.business()
		time.Sleep(600 * time.Millisecond)
		if len(tries) != 1 {
			t.Fatal("new activity did not wake the selector")
		}
		c.SetRecoveryAllowed(false)
		synctest.Wait()
		select {
		case <-canceled:
		default:
			t.Fatal("in-flight background handshake not canceled")
		}
	})
}

func TestRecoveryAllowsQUICRetransmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &transportLane{health: "https://node.test/health.bin", kind: "h3"}
		var reads int
		l.round = func(r *http.Request) (*http.Response, error) {
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-time.After(time.Second):
			}
			reads++
			return &http.Response{StatusCode: 200, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: io.NopCloser(bytes.NewReader(make([]byte, 32768)))}, nil
		}
		s := selector{ctx: t.Context(), androidVPN: true, dial: func(ctx context.Context, _ string) (*transportLane, error) {
			select {
			case <-time.After(1200 * time.Millisecond):
				return l, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		if lane, ok := s.recoverH3(nil); lane != l || !ok || reads != 2 {
			t.Fatal("recovery abandoned a healthy H3 handshake")
		}
	})
}

func TestAndroidFinalH3CheckAfterBusinessWentQuiet(t *testing.T) {
	for _, healthy := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := selector{ctx: ctx, androidVPN: true}
			old := &transportLane{health: "https://node.test/health.bin", kind: "h3", stats: func() uint64 { return 1024 }}
			old.active.Store(1)
			old.last.Store(time.Now().Add(-2500 * time.Millisecond).UnixNano())
			var checks atomic.Int32
			var closed atomic.Bool
			old.close = func() { closed.Store(true) }
			old.round = func(req *http.Request) (*http.Response, error) {
				checks.Add(1)
				if !healthy {
					<-req.Context().Done()
					return nil, req.Context().Err()
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: io.NopCloser(bytes.NewReader(make([]byte, 32768)))}, nil
			}
			done := make(chan struct{})
			go func() {
				s.drainH3(old, &transportLane{usable: func() bool { return true }})
				close(done)
			}()
			time.Sleep(5 * time.Second)
			if closed.Load() == healthy || checks.Load() != 1 {
				t.Fatalf("healthy=%t, closed=%t, final checks=%d", healthy, closed.Load(), checks.Load())
			}
			old.active.Store(0)
			<-done
		})
	}
}

func TestLossWindowIgnoresUnverifiedCounters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct{ proof, sent, lost string }{
			{"", "200", "100"}, {"Nexus2", "", ""}, {"Nexus2", "200", "invalid"}, {"Nexus2", "200", "300"},
		} {
			l := &transportLane{health: "https://node.test/health.bin", round: func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodHead {
					t.Fatalf("fast path requested %s", r.Method)
				}
				h := make(http.Header)
				h.Set("Proxy-Authentication-Info", tc.proof)
				h.Set("Nexus-QUIC-Sent", tc.sent)
				h.Set("Nexus-QUIC-Lost", tc.lost)
				return &http.Response{StatusCode: 200, Header: h, Body: http.NoBody}, nil
			}}
			window := lossWindow{remote: packetCounters{100, 1}, measured: time.Now()}
			if window.impaired(t.Context(), l) {
				t.Fatal("accepted unverified counters", tc)
			}
		}
	})
}

func TestLossEvidenceIsBoundToTheSamplingWindow(t *testing.T) {
	for _, tc := range []struct {
		first, last packetCounters
		want        bool
	}{
		{packetCounters{}, packetCounters{1000, 200}, false},
		{packetCounters{100, 1}, packetCounters{}, false},
		{packetCounters{100, 9}, packetCounters{120, 8}, false},
		{packetCounters{100, 1}, packetCounters{101, 2}, false},
		{packetCounters{100, 1}, packetCounters{1100, 50}, false},
		{packetCounters{100, 1}, packetCounters{1100, 51}, true},
	} {
		if got := tc.last.impairedSince(tc.first); got != tc.want {
			t.Errorf("%v to %v: impaired %t, want %t", tc.first, tc.last, got, tc.want)
		}
	}
}

func TestFastDownloadComparesUnloadedCarriers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var closed atomic.Bool
		var calls atomic.Int32
		round := func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			time.Sleep(time.Millisecond)
			return &http.Response{StatusCode: 200, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: io.NopCloser(bytes.NewReader(make([]byte, 32768)))}, nil
		}
		h2 := &transportLane{kind: "h2", health: "https://node.test/health.bin", round: round}
		fresh := &transportLane{kind: "h3", health: h2.health, close: func() { closed.Store(true) }, round: func(r *http.Request) (*http.Response, error) {
			time.Sleep(5 * time.Millisecond)
			resp, err := round(r)
			resp.Header.Set("Nexus-QUIC-Sent", strconv.Itoa(int(calls.Load())*100))
			resp.Header.Set("Nexus-QUIC-Lost", "1")
			return resp, err
		}}
		s := selector{ctx: t.Context(), lane: &transportLane{kind: "h3", round: func(*http.Request) (*http.Response, error) {
			t.Error("sampled saturated lane")
			return nil, errors.New("busy")
		}},
			dial: func(context.Context, string) (*transportLane, error) { return fresh, nil }}
		if slow, healthy := s.slowerOnFreshH3(h2); slow || healthy || calls.Load() != 5 || !closed.Load() {
			t.Fatal("expected an inconclusive comparison and a closed temporary carrier")
		}
	})
}

func TestAndroidSlowRequiresTwoComparisons(t *testing.T) {
	t.Run("throttled", func(t *testing.T) { testAndroidSlow(t, 25000, false, false) })
	t.Run("bursty-download", func(t *testing.T) { testAndroidSlow(t, 1<<20, true, true) })
	t.Run("busy-lossless-download", func(t *testing.T) { testAndroidSlow(t, 1<<20, true, false) })
}

func testAndroidSlow(t *testing.T, bytesPerTick uint64, bursty, loss bool) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var received atomic.Uint64
		var checks, h2Checks atomic.Int32
		answer := func() *http.Response {
			return &http.Response{StatusCode: 200, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: io.NopCloser(bytes.NewReader(make([]byte, 32768)))}
		}
		h3 := &transportLane{kind: "h3", health: "https://node.test/health.bin", stats: received.Load, close: func() {}}
		h3.minRTT = func() time.Duration { return 5 * time.Millisecond }
		var firstHealthyBurst atomic.Int64
		h3.srtt = func() time.Duration {
			if n := firstHealthyBurst.Load(); n != 0 {
				since := time.Since(time.Unix(0, n))
				if since >= time.Second && since < 3*time.Second {
					return 5 * time.Millisecond // normal business between two faults
				}
			}
			return 50 * time.Millisecond
		}
		var heads atomic.Int32
		h3.round = func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				n := int64(heads.Add(1))
				res := answer()
				res.Header.Set("Nexus-QUIC-Sent", strconv.FormatInt(n*1024, 10))
				if loss {
					n *= 128
				}
				res.Header.Set("Nexus-QUIC-Lost", strconv.FormatInt(n, 10))
				return res, nil
			}
			if checks.Add(1) == 2 {
				time.Sleep(time.Millisecond)
			} else {
				time.Sleep(5 * time.Millisecond)
			}
			return answer(), nil
		}
		h2 := &transportLane{kind: "h2", health: h3.health, close: func() {}, usable: func() bool { return true }, round: func(*http.Request) (*http.Response, error) {
			h2Checks.Add(1)
			time.Sleep(500 * time.Microsecond)
			return answer(), nil
		}}
		var fresh atomic.Int32
		s := &selector{ctx: ctx, androidVPN: true, lane: h3, events: make(chan string, 1), dial: func(_ context.Context, kind string) (*transportLane, error) {
			if kind == "h2" {
				return h2, nil
			}
			epoch := fresh.Add(1)
			if epoch == 2 && time.Since(time.Unix(0, firstHealthyBurst.Load())) < 3*time.Second {
				t.Error("repeated capacity comparison before the new fault")
			}
			seen := 0
			return &transportLane{kind: "h3", health: h3.health, close: func() {}, round: func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodGet {
					checks.Add(1)
				}
				seen++
				if epoch == 1 {
					time.Sleep(500 * time.Microsecond)
				} else {
					time.Sleep(5 * time.Millisecond)
				}
				res := answer()
				res.Header.Set("Nexus-QUIC-Sent", strconv.Itoa(100*seen))
				if epoch == 1 {
					res.Header.Set("Nexus-QUIC-Lost", "0")
					if req.Method == http.MethodHead {
						firstHealthyBurst.Store(time.Now().UnixNano())
					}
				} else if loss {
					res.Header.Set("Nexus-QUIC-Lost", strconv.Itoa(12*seen))
				}
				return res, nil
			}}, nil
		}}
		h3.active.Store(1)
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		if bursty {
			h3.wake = make(chan struct{}, 1)
			_, out := io.Pipe()
			defer out.Close()
			go io.Copy(io.Discard, &stream{in: r, out: out, l: h3})
		}
		started := time.Now()
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-time.After(100 * time.Millisecond):
					n := bytesPerTick
					if bursty && loss && time.Since(started) < 1500*time.Millisecond {
						// Get a healthy capacity result before the lossy burst.
						// A quick HEAD can still succeed through downlink loss.
						n = 25000
					}
					received.Add(n)
					if bursty {
						if _, err := w.Write([]byte{1}); err != nil {
							return
						}
					} else {
						h3.delivered.Add(bytesPerTick)
						h3.business()
					}
				}
			}
		}()
		done := make(chan struct{})
		go func() { s.watch(); close(done) }()
		timeout := 10 * time.Second
		if !bursty {
			timeout += 10 * time.Minute // the first pair of comparisons found a healthy path
		}
		select {
		case kind := <-s.events:
			wantObjects := int32(4)
			if bursty {
				wantObjects += 2 // healthy pair during warm-up
			}
			if bursty && (!loss || fresh.Load() != 2) || kind != "h2" || checks.Load() != wantObjects || checks.Load() != h2Checks.Load() {
				t.Errorf("switched to %s after %d H3 and %d H2 objects, fresh H3 dials=%d", kind, checks.Load(), h2Checks.Load(), fresh.Load())
			}
		case <-time.After(timeout):
			if !bursty || loss || checks.Load() != 0 || h2Checks.Load() != 0 || heads.Load() < 2 || heads.Load() > 5 {
				t.Fatalf("H3 retained after %d/%d objects, bursty=%t loss=%t", checks.Load(), h2Checks.Load(), bursty, loss)
			}
		}
		h3.active.Store(0)
		time.Sleep(time.Second)
		cancel()
		<-done
	})
}

func TestFailoverInterruptsOnlyPendingConnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old := &transportLane{kind: "h3", usable: func() bool { return true }}
		old.openCtx, old.cancelOpens = context.WithCancel(t.Context())
		client := Client{s: &selector{ctx: t.Context(), lane: old, events: make(chan string, 1)}}
		var established context.Context
		old.round = func(req *http.Request) (*http.Response, error) {
			established = req.Context()
			return &http.Response{StatusCode: 200, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: http.NoBody}, nil
		}
		stream, err := client.DialTCP(t.Context(), "destination.test:443", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		waiting := make(chan struct{})
		old.round = func(req *http.Request) (*http.Response, error) {
			close(waiting)
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		result := make(chan error, 1)
		go func() {
			_, err := client.DialTCP(t.Context(), "destination.test:443", []byte("initial"))
			result <- err
		}()
		<-waiting
		client.s.set(old, &transportLane{kind: "h2"})
		var failure *Error
		if err := <-result; !errors.As(err, &failure) || failure.Code != OutcomeUnknown {
			t.Fatalf("pending CONNECT returned %v", err)
		}
		if err := established.Err(); err != nil || old.active.Load() != 1 {
			t.Fatal("failover interrupted the established stream")
		}
	})
}

func TestFirstStalledWindowRacesAuthenticatedCarriers(t *testing.T) {
	for _, tc := range []struct{ rtt, timeout time.Duration }{
		{25 * time.Millisecond, 300 * time.Millisecond},
		{180 * time.Millisecond, 540 * time.Millisecond},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			start := time.Now()
			var checks atomic.Int32
			h3 := &transportLane{kind: "h3", health: "https://node.test/health", stats: func() uint64 { return 0 },
				srtt: func() time.Duration { return tc.rtt }, close: func() {}}
			h3.active.Store(1)
			h3.opening.Store(1)
			h3.submit()
			h3.round = func(r *http.Request) (*http.Response, error) {
				checks.Add(1)
				end, _ := r.Context().Deadline()
				if r.Method != http.MethodHead || time.Until(end) != tc.timeout {
					t.Error("H3 did not use its measured RTT budget")
				}
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			s := selector{ctx: ctx, lane: h3, events: make(chan string, 1)}
			s.dial = func(_ context.Context, kind string) (*transportLane, error) {
				if kind != "h2" || time.Since(start) != 500*time.Millisecond {
					t.Error("fallback was not dialed in the first weak window")
				}
				time.Sleep(400 * time.Millisecond)
				return &transportLane{kind: "h2", health: h3.health, close: func() {}, round: func(r *http.Request) (*http.Response, error) {
					if r.Method != http.MethodHead || r.Header.Get("Proxy-Authorization") != "proof" {
						t.Error("missing fresh H2 authorization")
					}
					time.Sleep(120 * time.Millisecond)
					return &http.Response{StatusCode: 200, Header: http.Header{"Proxy-Authentication-Info": {"Nexus2"}}, Body: http.NoBody}, nil
				}, proof: "proof"}, nil
			}
			done := make(chan struct{})
			go func() { s.watch(); close(done) }()
			select {
			case kind := <-s.events:
				if kind != "h2" || checks.Load() != 1 || time.Since(start) != 500*time.Millisecond+max(tc.timeout, 520*time.Millisecond) {
					t.Fatal("selection waited for serial checks or skipped authentication")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("H2 was not selected")
			}
			cancel()
			<-done
		})
	}
}
