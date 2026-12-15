package transport

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apernet/quic-go/http3"
)

type transportLane struct {
	authority    string
	h3           *http3.ClientConn
	proof        string
	kind         string
	round        func(*http.Request) (*http.Response, error)
	close        func()
	stats        func() uint64
	srtt         func() time.Duration
	minRTT       func() time.Duration
	packets      func() packetCounters
	interactive  func()
	dead         <-chan struct{}
	usable       func() bool
	openCtx      context.Context
	cancelOpens  context.CancelFunc
	active       atomic.Int64
	opening      atomic.Int64
	wake         chan<- struct{}
	stalledReads atomic.Uint64
	delivered    atomic.Uint64
	submitted    atomic.Uint64
	last         atomic.Int64
	ack          atomic.Bool
	peerPad      atomic.Bool
	disablePad   bool
	expiry       *atomic.Int64
	health       string
}

type selector struct {
	reconnect       *reconnectAttempt // protected by mu
	ctx             context.Context
	events          chan string
	mu              sync.Mutex
	lane            *transportLane
	mode            string
	androidVPN      bool
	wake            chan struct{}
	recoveryMu      sync.Mutex
	recoveryBlocked atomic.Bool
	cancelRecovery  context.CancelFunc
	dial            func(context.Context, string) (*transportLane, error)
}

func signal(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (l *transportLane) business() {
	l.last.Store(time.Now().UnixNano())
	signal(l.wake)
}

func (l *transportLane) submit() {
	l.submitted.Add(1)
	l.business()
}

func (s *selector) setRecoveryAllowed(allowed bool) {
	s.recoveryMu.Lock()
	if s.recoveryBlocked.Swap(!allowed) != !allowed {
		if !allowed && s.cancelRecovery != nil {
			s.cancelRecovery()
		}
		signal(s.wake)
	}
	s.recoveryMu.Unlock()
}

func (s *selector) current() *transportLane { s.mu.Lock(); defer s.mu.Unlock(); return s.lane }
func (s *selector) set(old, l *transportLane) bool {
	s.mu.Lock()
	if s.lane != old || s.ctx.Err() != nil {
		s.mu.Unlock()
		l.close()
		return false
	}
	s.lane = l
	if old.cancelOpens != nil {
		old.cancelOpens()
	}
	trace("selected", l.kind, "")
	s.mu.Unlock()
	select {
	case s.events <- l.kind:
	case <-s.ctx.Done():
	}
	return true
}

type coldH3ProgressKey struct{}

func (s *selector) initial() (*transportLane, error) {
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	if s.mode != "auto" {
		return s.dial(ctx, s.mode)
	}
	type result struct {
		l *transportLane
		e error
	}
	const preference = 250 * time.Millisecond
	start := time.Now()
	coldAndroid := s.androidVPN && s.current() == nil
	var progress atomic.Bool
	if coldAndroid {
		ctx = context.WithValue(ctx, coldH3ProgressKey{}, &progress)
	}
	waitUntil := func(deadline time.Time) bool {
		if d := time.Until(deadline); d > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(d):
			}
		}
		return ctx.Err() == nil
	}
	ch := make(chan result)
	attempt := func(kind string) {
		if kind == "h2" && !coldAndroid && !waitUntil(start.Add(preference)) {
			return
		}
		l, e := s.dial(ctx, kind)
		if kind == "h2" && e == nil && coldAndroid {
			// Keep the old head start on fast links. A progressing H3 handshake
			// also keeps the original lead over an already-complete H2 dial.
			ready := time.Now()
			if !waitUntil(start.Add(preference)) || (progress.Load() && !waitUntil(ready.Add(preference))) {
				l.close()
				return
			}
		}
		select {
		case ch <- result{l, e}:
		case <-ctx.Done():
			if l != nil {
				l.close()
			}
		}
	}
	go attempt("h3")
	go attempt("h2")
	var last error
	for range 2 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case r := <-ch:
			if r.e == nil {
				return r.l, nil
			}
			last = r.e
			if terminalDialError(last) {
				return nil, last
			}
		}
	}
	return nil, last
}

// The controlled site serves a bounded zero-filled object independent of the target app.
func (s *selector) capacity(l *transportLane) time.Duration {
	ctx, cancel := context.WithTimeout(s.ctx, 850*time.Millisecond)
	defer cancel()
	return s.capacityContext(ctx, l, nil, nil, 0)
}

type healthReply uint8

const (
	inconclusiveReply healthReply = iota
	noReplyBeforeDeadline
	authenticatedReply
)

func (s *selector) capacityContext(ctx context.Context, l *transportLane, measured *packetCounters, reply *healthReply, headerBudget time.Duration) time.Duration {
	var headerTimer *time.Timer
	if reply != nil {
		*reply = inconclusiveReply
	}
	if headerBudget > 0 {
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		defer cancel(nil)
		// Once headers arrive the body still gets its full capacity budget.
		headerTimer = time.AfterFunc(headerBudget, func() { cancel(context.DeadlineExceeded) })
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", l.health, nil)
	l.healthHeaders(req)
	start := time.Now()
	resp, e := l.round(req)
	if headerTimer != nil {
		headerTimer.Stop()
	}
	if e != nil {
		if reply != nil && s.ctx.Err() == nil && errors.Is(context.Cause(ctx), context.DeadlineExceeded) &&
			(errors.Is(e, context.DeadlineExceeded) || errors.Is(e, context.Canceled)) {
			*reply = noReplyBeforeDeadline
		}
		trace("health_no_headers", l.kind, "")
		trace("health_fail", l.kind, "")
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || l.accepted(resp) != nil {
		l.ack.Store(false)
		trace("health_headers_rejected", l.kind, "")
		trace("health_fail", l.kind, "")
		return 0
	}
	trace("health_headers_ok", l.kind, "")
	if reply != nil {
		*reply = authenticatedReply
	}
	n, e := io.Copy(io.Discard, io.LimitReader(resp.Body, 32769))
	if e != nil || n != 32768 {
		// The authenticated headers qualify the socket for short standby.
		// Only the entire, exact object qualifies as a capacity measurement.
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) || e == nil {
			l.ack.Store(false)
		}
		trace("health_fail", l.kind, "")
		return 0
	}
	if measured != nil {
		*measured = responseCounters(resp)
	}
	trace("health_ok", l.kind, "")
	// Some Android monotonic clocks have a coarser tick than a LAN health GET.
	// An authenticated TLS response with the exact body length is still success.
	return max(time.Since(start), time.Nanosecond)
}

type packetCounters struct{ sent, lost uint64 }

func responseCounters(resp *http.Response) packetCounters {
	sent, err1 := strconv.ParseUint(resp.Header.Get("Nexus-QUIC-Sent"), 10, 64)
	lost, err2 := strconv.ParseUint(resp.Header.Get("Nexus-QUIC-Lost"), 10, 64)
	if err1 != nil || err2 != nil || lost > sent {
		return packetCounters{}
	}
	return packetCounters{sent, lost}
}

func (l *transportLane) localCounters() packetCounters {
	if l.packets != nil {
		return l.packets()
	}
	return packetCounters{}
}

func (p packetCounters) impairedSince(start packetCounters) bool {
	if start.sent == 0 || p.sent <= start.sent || p.lost < start.lost {
		return false
	}
	sent, lost := p.sent-start.sent, p.lost-start.lost
	// Three losses and at least 5% of sent packets distinguish sustained
	// congestion from occasional retransmission on an otherwise fast path.
	return lost >= 3 && lost >= 1+(sent-1)/20
}

type lossWindow struct {
	local, remote  packetCounters
	measured, next time.Time
}

func (w *lossWindow) impaired(ctx context.Context, l *transportLane) bool {
	if time.Now().Before(w.next) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 850*time.Millisecond)
	defer cancel()
	var remote packetCounters
	if resp, err := l.healthHead(ctx); err == nil && l.accepted(resp) == nil {
		remote = responseCounters(resp)
	}
	local := l.localCounters()
	now := time.Now()
	recent := now.Sub(w.measured) <= 6*time.Second
	impaired := recent && (remote.impairedSince(w.remote) || local.impairedSince(w.local))
	w.local, w.remote, w.measured = local, remote, now
	if recent && !impaired {
		w.next = now.Add(3 * time.Second)
	}
	return impaired
}

// Compare equally loaded carriers. An idle H2 probe must not win solely
// because the old H3 connection is already serving a saturated download.
func (s *selector) slowerOnFreshH3(h2 *transportLane) (slow, healthy bool) {
	h3, err := s.probeH3(s.ctx)
	if err != nil {
		return false, false
	}
	defer h3.close()
	beforeLocal := h3.localCounters()
	var beforeRemote packetCounters
	var totalH3, totalH2 time.Duration
	bothFast := true
	for i := range 2 {
		ctx, cancel := context.WithTimeout(s.ctx, 850*time.Millisecond)
		var remote packetCounters
		done := make(chan time.Duration, 1)
		go func() { done <- s.capacityContext(ctx, h3, &remote, nil, 0) }()
		h2time := s.capacityContext(ctx, h2, nil, nil, 0)
		h3time := <-done
		cancel()
		if h2time == 0 || h3time == 0 {
			return false, false
		}
		if i == 0 {
			beforeRemote = remote
		}
		if h2time == time.Nanosecond {
			h2time = 2 * time.Millisecond // below clock resolution, as in slowAndroidSample
		}
		totalH2 += h2time
		totalH3 += h3time
		bothFast = bothFast && h3time <= 2*h2time
	}
	// GET response counters precede the body. Sample again once both
	// objects have arrived so their packet losses are accounted for.
	ctx, cancel := context.WithTimeout(s.ctx, 850*time.Millisecond)
	defer cancel()
	resp, err := h3.healthHead(ctx)
	if err != nil || h3.accepted(resp) != nil {
		return false, false
	}
	remote, local := responseCounters(resp), h3.localCounters()
	lossy := remote.impairedSince(beforeRemote) || local.impairedSince(beforeLocal)
	healthy = bothFast && beforeRemote.sent > 0 && remote.sent > beforeRemote.sent &&
		remote.lost == beforeRemote.lost && local.lost == beforeLocal.lost
	return lossy && totalH3 > 2*totalH2, healthy
}

func (s *selector) probeH3(parent context.Context) (*transportLane, error) {
	ctx, cancel := context.WithTimeout(parent, time.Second)
	defer cancel()
	return s.dial(ctx, "h3")
}

func authenticatedHead(parent context.Context, l *transportLane, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	resp, err := l.healthHead(ctx)
	ok := err == nil && resp.StatusCode == http.StatusOK && l.accepted(resp) == nil
	if ok {
		trace("head_ok", l.kind, "")
	} else {
		trace("head_fail", l.kind, "")
	}
	return ok
}

// Start the challenge while H2 is being prepared. Without an RTT sample it
// can also be retained until the second weak window.
type h3Challenge struct {
	lane      *transportLane
	delivered uint64
	answer    chan bool
	cancel    context.CancelFunc
}

func (s *selector) firstH3Challenge(l *transportLane, delivered uint64) *h3Challenge {
	ctx, cancel := context.WithCancel(s.ctx)
	p := &h3Challenge{l, delivered, make(chan bool, 1), cancel}
	go func() {
		budget := l.challengeBudget()
		if budget == 0 {
			p.answer <- authenticatedHead(ctx, l, 850*time.Millisecond)
			return
		}
		probe, done := context.WithTimeout(ctx, budget)
		defer done()
		resp, err := l.healthHead(probe)
		// An immediate stream error cannot establish that the whole path died.
		failed := resp == nil && errors.Is(probe.Err(), context.DeadlineExceeded)
		select {
		case <-l.dead:
			failed = true
		default:
		}
		if err == nil && (resp.StatusCode != http.StatusOK || l.accepted(resp) != nil) {
			failed = true
		}
		if failed && resp == nil {
			trace("h3_probe_timeout", l.kind, "")
		}
		p.answer <- !failed
	}()
	return p
}

// Before QUIC has an RTT sample, retain the conservative two-challenge decision.
func (l *transportLane) challengeBudget() time.Duration {
	if l.srtt != nil {
		if rtt := l.srtt(); rtt > 0 {
			return max(300*time.Millisecond, 3*rtt)
		}
	}
	return 0
}

func (s *selector) checkStalledH3(l *transportLane, delivered uint64, first *h3Challenge) <-chan bool {
	reachable := make(chan bool, 1)
	go func() {
		var ok bool
		if first != nil {
			defer first.cancel()
			ok = <-first.answer
		}
		if !ok && l.challengeBudget() == 0 && l.active.Load() > 0 && l.delivered.Load() == delivered {
			ok = authenticatedHead(s.ctx, l, 1700*time.Millisecond)
		}
		reachable <- ok
	}()
	return reachable
}

func (s *selector) recoverH3(compare *transportLane) (*transportLane, bool) {
	s.recoveryMu.Lock()
	if s.recoveryBlocked.Load() {
		s.recoveryMu.Unlock()
		return nil, false
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.cancelRecovery = cancel
	s.recoveryMu.Unlock()
	defer func() {
		s.recoveryMu.Lock()
		cancel()
		s.cancelRecovery = nil
		s.recoveryMu.Unlock()
	}()
	// H2 is still serving traffic. Give the replacement the same handshake
	// budget as a cold dial, including a lost initial QUIC packet.
	handshake, finish := context.WithTimeout(ctx, 5*time.Second)
	q, err := s.dial(handshake, "h3")
	finish()
	if err != nil {
		return nil, false
	}
	// Active H2 remains available while both full authenticated objects arrive.
	check, done := context.WithTimeout(ctx, 5*time.Second)
	defer done()
	for range 2 {
		var h2Sample chan time.Duration
		h2ctx, stopH2 := context.WithCancel(check)
		if compare != nil {
			// A rate-limited H3 can answer both requests. Require its capacity
			// to recover before moving new traffic back from the faster H2.
			h2Sample = make(chan time.Duration, 1)
			go func() { h2Sample <- s.capacityContext(h2ctx, compare, nil, nil, 0) }()
		}
		h3time := s.capacityContext(check, q, nil, nil, 0)
		// An H2 object still pending when H3 finishes cannot win this comparison.
		stopH2()
		if h3time == 0 {
			return q, false
		}
		if h2Sample != nil {
			h2time := <-h2Sample
			// 32 KiB in 16 ms already exceeds the weak-window rate. A warm
			// sub-millisecond H2 must not defeat a healthy new H3 on a LAN.
			if h3time > 16*time.Millisecond && slowAndroidSample(h3time, h2time) {
				return q, false
			}
		}
	}
	return q, check.Err() == nil
}

func (s *selector) prebuildH2() (<-chan *transportLane, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	ready := make(chan *transportLane)

	go func() {
		alt, _ := s.dial(ctx, "h2")
		select {
		case ready <- alt:
		case <-ctx.Done():
			if alt != nil {
				alt.close()
			}
		}
		close(ready)
	}()
	return ready, cancel
}

func (s *selector) watch() {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	var prev, previousStalls, previousDelivered uint64
	var answered, previousSubmitted, peakRate uint64
	var sampled, peakAt, nextCapacity, lastHeadOK, nextReview, lastBurst time.Time
	var previousPackets packetCounters
	lastProgress := time.Now()
	var weak int
	var lastDelivery, checkPauseAt, nextExpected time.Time
	var dropping bool
	var observed *transportLane
	var losses lossWindow
	var healthyBurst bool
	const firstRetry = 2 * time.Second
	probeInterval := firstRetry
	var compareRecovery *transportLane
	var lastH2, failedH2 time.Time
	nextProbe := time.Now().Add(firstRetry)
	// Only watch owns the pending dial. Cancel also closes a completed, unused handshake.
	var pending <-chan *transportLane
	var abandon context.CancelFunc
	var owner *transportLane
	var standby *transportLane
	var standbyUntil time.Time
	var first *h3Challenge
	discardFirst := func() {
		if first != nil {
			first.cancel()
			first = nil
		}
	}
	defer discardFirst()
	closeStandby := func() {
		if standby != nil {
			standby.close()
			standby = nil
		}
	}
	defer closeStandby()
	discard := func() {
		if pending != nil {
			abandon()
			pending = nil
		}
	}
	defer discard()
	for {
		l := s.current()
		if s.androidVPN && s.wake != nil {
			last := time.Unix(0, l.last.Load())
			sleep := l.active.Load() == 0 || l.opening.Load() == 0 && time.Since(last) > 3*time.Second && checkPauseAt.IsZero()
			if l.kind == "h2" {
				sleep = s.recoveryBlocked.Load() || last.Before(nextProbe) || time.Since(last) > time.Second
			}
			if sleep {
				discard()
				discardFirst()
				closeStandby()
				weak = 0
				tick.Stop()
				select {
				case <-s.ctx.Done():
					return
				case <-s.wake:
				}
				tick.Reset(500 * time.Millisecond)
				continue
			}
		}
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
		l = s.current()
		if first != nil && (first.lane != l || first.delivered != l.delivered.Load()) {
			discardFirst()
		}
		if standby != nil && (observed != l || !time.Now().Before(standbyUntil) || !standby.usable()) {
			closeStandby()
		}
		if observed != l {
			weak = 0
			prev = 0
			previousStalls = 0
			previousDelivered = 0
			lastDelivery, checkPauseAt, nextExpected = time.Time{}, time.Time{}, time.Time{}
			dropping = false
			answered, previousSubmitted, peakRate = 0, 0, 0
			sampled = time.Now().Add(-500 * time.Millisecond)
			peakAt, nextCapacity, lastHeadOK, nextReview, lastBurst = time.Time{}, time.Time{}, time.Time{}, time.Time{}, time.Time{}
			previousPackets = packetCounters{}
			lastProgress = time.Now()
			observed = l
			losses = lossWindow{}
			healthyBurst = false
		}
		if owner != l {
			discard()
		}
		if l.kind == "h2" {
			if compareRecovery != l {
				compareRecovery = nil
			}
			// Only business I/O after the deadline unlocks a recovery dial. An
			// open, quiet stream (or a finished burst during backoff) sends nothing.
			last := time.Unix(0, l.last.Load())
			if s.recoveryBlocked.Load() || last.Before(nextProbe) || time.Since(last) > time.Second {
				continue
			}
			started := time.Now()
			trace("recovery_start", "h3", "")
			q, ok := s.recoverH3(compareRecovery)
			if ok && !s.recoveryBlocked.Load() {
				trace("recovery_ok", "h3", "")
				if s.set(l, q) {
					prev = q.stats()
					lastProgress = time.Now()
					weak = 0
					go s.retire(l)
				}
				continue
			}
			if q != nil {
				q.close()
			}
			trace("recovery_fail", "h3", "")
			if !s.recoveryBlocked.Load() {
				probeInterval = min(8*time.Second, 2*probeInterval)
			}
			// Include handshake time in the interval so a black hole does not
			// add its full dial timeout to the next opportunity.
			nextProbe = started.Add(probeInterval)
			if finished := time.Now(); finished.After(nextProbe) {
				nextProbe = finished
			}
			continue
		}
		now := l.stats()
		delivered := l.delivered.Load()
		budget := l.challengeBudget()
		businessStalled := (s.androidVPN || budget > 0) && delivered == previousDelivered && now-prev < 32768
		bulk := delivered-previousDelivered >= 32768
		moved := delivered != previousDelivered
		at := time.Now()
		rate := uint64(float64(delivered-previousDelivered) / max(at.Sub(sampled).Seconds(), 0.001))
		rateDropped := peakRate >= 2<<20 && rate < peakRate/2 && at.Sub(peakAt) < 6*time.Second
		if rate >= peakRate || at.Sub(peakAt) >= 6*time.Second {
			peakRate, peakAt = rate, at
		}
		sampled = at
		previousDelivered = delivered
		delta := now - prev
		prev = now
		if delta != 0 || l.active.Load() == 0 {
			lastProgress = time.Now()
		}
		gone := false
		select {
		case <-l.dead:
			gone = true
		default:
		}
		submitted := l.submitted.Load()
		if moved || delta != 0 && l.opening.Load() == 0 {
			// Established uploads normally receive QUIC ACKs without any
			// application response. A pending CONNECT still needs its reply.
			answered = submitted
		}
		packets := l.localCounters()
		loss := packets.impairedSince(previousPackets)
		previousPackets = packets
		var inflated bool
		if l.minRTT != nil {
			minimum := l.minRTT()
			inflated = minimum > 0 && l.srtt() > max(2*minimum, minimum+20*time.Millisecond)
		}
		stalls := l.stalledReads.Load()
		waited := stalls != previousStalls
		lastIO := time.Unix(0, l.last.Load())
		if moved {
			// Allow a sparse source its observed interval plus half a window.
			// Several reads in one window already establish continuous delivery.
			grace := 1250 * time.Millisecond
			if gap := lastIO.Sub(lastDelivery); gap > 0 && gap <= 3*time.Second {
				grace = gap + 250*time.Millisecond
				// Keep the expected return of a periodic burst even when its
				// final small batch arrives in the next sampling window.
				if expected := lastIO.Add(gap + 50*time.Millisecond); expected.After(nextExpected) {
					nextExpected = expected
				}
			}
			if stalls-previousStalls >= 2 {
				grace = 0
			}
			if at.Sub(lastHeadOK) < 5*time.Second {
				// A short healthy pause can recur between application bursts.
				// Keep the deadline armed in case this pause lasts longer.
				grace = max(grace, time.Second, nextExpected.Sub(lastIO))
			}
			lastDelivery, checkPauseAt = lastIO, lastIO.Add(grace)
		} else if l.active.Load() == 0 {
			checkPauseAt = time.Time{}
		}
		previousStalls = stalls
		waiting := l.opening.Load() > 0 || previousSubmitted > answered && delta == 0
		previousSubmitted = submitted
		downloadPaused := !moved && !waiting && !checkPauseAt.IsZero() && !at.Before(checkPauseAt)
		if downloadPaused || !moved && waiting {
			checkPauseAt = time.Time{}
		}
		// A partial last window can look slow. Wait for another delivery
		// window unless a still-busy stream qualifies for the loss HEAD.
		busyNow := delta >= 1<<20 && at.Sub(lastIO) <= 50*time.Millisecond
		confirmedDrop := moved && rateDropped && (dropping || busyNow)
		dropping = moved && rateDropped
		// Delivered bytes are demand, not a capacity estimate. A low stable
		// rate (including a source that paces each read) needs no probes.
		suspect := waiting && !moved || confirmedDrop || moved && (loss || inflated)
		if businessStalled && at.Sub(lastHeadOK) < 5*time.Second &&
			(submitted == answered || at.Sub(lastProgress) < 500*time.Millisecond) {
			suspect = false
		}
		if downloadPaused {
			businessStalled, suspect = true, true
		}
		idle := time.Since(lastIO) > 3*time.Second
		idle = idle && l.opening.Load() == 0 && !downloadPaused
		if l.active.Load() == 0 || (!gone && (!suspect || idle)) {
			if moved && !suspect {
				healthyBurst = false // a future slowdown is a new episode
			}
			discard()
			discardFirst()
			if l.active.Load() == 0 || idle {
				closeStandby()
			}
			weak = 0
			continue
		}
		weak++
		if weak == 1 {
			trace("weak_window", l.kind, "")
		}
		if weak < 2 && budget == 0 && !downloadPaused {
			if businessStalled {
				first = s.firstH3Challenge(l, delivered)
			}
			if standby == nil && delta == 0 && time.Since(lastH2) >= 10*time.Second && at.Sub(lastHeadOK) >= 10*time.Minute {
				lastH2 = time.Now()
				pending, abandon = s.prebuildH2()
				owner = l
			}
			continue
		}
		weak = 0
		if !businessStalled {
			discardFirst()
		}
		bursty := !businessStalled && delta >= 1<<20 && (waited || rateDropped || loss)
		if bursty {
			// A paced source can change rate in a single busy window. During
			// backoff, confirm that the symptom persists before sampling loss.
			sustained := at.Sub(lastBurst) <= 750*time.Millisecond
			lastBurst = at
			if at.Before(nextCapacity) && (healthyBurst || !loss && !sustained) || !losses.impaired(s.ctx, l) {
				continue
			}
		} else if !businessStalled && at.Before(nextCapacity) {
			// A fresh slowdown during capacity backoff gets a cheap round
			// trip. An application-imposed rate change will still answer fast.
			if at.Before(nextReview) || budget == 0 {
				continue
			}
			nextReview = at.Add(15 * time.Second)
			start := time.Now()
			limit := max(20*time.Millisecond, 4*l.srtt())
			if authenticatedHead(s.ctx, l, budget) && time.Since(start) <= limit && !loss {
				continue
			}
			nextCapacity = time.Time{}
		}
		if !businessStalled && !gone && standby == nil && pending == nil && time.Since(failedH2) < 10*time.Second {
			continue
		}
		sample := make(chan time.Duration, 1)
		var h3Reply healthReply
		capacityLimit := max(850*time.Millisecond, budget)
		measureH3 := func(bulk bool, limit time.Duration) {
			ctx, cancel := context.WithTimeout(s.ctx, limit)
			defer cancel()
			headerBudget := budget
			if bulk {
				// A full health object's worth of business has reached the
				// application. Measure throughput even if its response queues.
				headerBudget = 0
			}
			sample <- s.capacityContext(ctx, l, nil, &h3Reply, headerBudget)
		}
		var reachable <-chan bool
		if businessStalled {
			// A one-way block can still deliver QUIC ACKs and retransmissions.
			// Test new round trips while the authenticated fallback is being built.
			if first == nil {
				first = s.firstH3Challenge(l, delivered)
			}
			reachable = s.checkStalledH3(l, delivered, first)
			first = nil
			if downloadPaused || at.Sub(lastHeadOK) < 10*time.Minute && !gone {
				// Recheck reachability without another H2 handshake. A missing
				// round trip still permits immediate fallback during backoff.
				if <-reachable {
					answered = submitted
					lastHeadOK = time.Now()
					continue
				}
				reachable = nil
				if downloadPaused {
					if l.active.Load() == 0 || l.delivered.Load() != delivered {
						continue
					}
					// A failed fallback dial must not strand the waiting reader.
					checkPauseAt = time.Now().Add(10 * time.Second)
				}
			}
		} else if !bursty {
			go measureH3(bulk, capacityLimit)
		}
		var alt *transportLane
		reused := standby != nil
		if reused {
			alt, standby = standby, nil
			trace("standby_reuse", alt.kind, "")
		} else if pending != nil {
			alt = <-pending
			discard()
		} else {
			lastH2 = time.Now()
			ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
			alt, _ = s.dial(ctx, "h2")
			cancel()
		}
		if alt == nil {
			failedH2 = time.Now()
			continue
		}
		var degraded, healthyCapacity bool
		if bursty {
			degraded, healthyCapacity = s.slowerOnFreshH3(alt)
			healthyBurst = healthyCapacity
		} else if !businessStalled {
			h2time := s.capacity(alt)
			h3time := <-sample
			degraded = h2time > 0 && (h3time == 0 || h3time > 4*h2time)
			bulk = bulk || l.delivered.Load()-delivered >= 32768
			expiredH3 := !bulk && budget > 0 && h3Reply == noReplyBeforeDeadline
			if s.androidVPN || expiredH3 {
				degraded = slowAndroidSample(h3time, h2time)
				if degraded && !expiredH3 && !(h3time == 0 && l.stats() == now) {
					limit := capacityLimit
					if bulk && budget > 0 {
						// Allow the same object four H2 transfer times plus an
						// RTT of slack, with the usual H3 liveness floor.
						limit = min(capacityLimit, max(budget, 4*h2time+budget/3))
					}
					go measureH3(bulk, limit)
					h2time = s.capacity(alt)
					h3time = <-sample
					degraded = slowAndroidSample(h3time, h2time)
					if bulk && budget > 0 && h3time == 0 {
						// H2 may also have slowed during this comparison. The
						// timeout only proves a ratio against the new H2 sample.
						degraded = slowAndroidSample(limit, h2time)
					}
				}
				// A missing round trip can outlast the last buffered business reply.
				latest := l.delivered.Load()
				if (h2time == 0 || expiredH3) && h3time == 0 && h3Reply != authenticatedReply && alt.ack.Load() && l.active.Load() > 0 && (latest == delivered || expiredH3) {
					businessStalled = true
					// Buffered business may arrive after a block. Challenge once
					// after that delivery while H2 authenticates. Any further
					// business during this decision keeps the active lane.
					buffered := latest != delivered
					delivered = latest
					if h3Reply != noReplyBeforeDeadline || buffered {
						first = s.firstH3Challenge(l, delivered)
					} else {
						trace("get_challenge_timeout", l.kind, "")
					}
					if budget == 0 || first != nil {
						reachable = s.checkStalledH3(l, delivered, first)
					} else {
						trace("h3_probe_timeout", l.kind, "")
					}
					first = nil
				}
			}
			healthyCapacity = h2time > 0 && h3time > 0 && !degraded
		}
		keep := s.androidVPN && alt.ack.Load()
		if businessStalled {
			verified := authenticatedHead(s.ctx, alt, 2*time.Second)
			keep = verified
			responsive := reachable != nil && <-reachable
			if responsive {
				answered = submitted
				lastHeadOK = time.Now()
			}
			degraded = verified && !responsive && l.active.Load() > 0 && l.delivered.Load() == delivered
		}
		if healthyCapacity {
			nextCapacity = time.Now().Add(10 * time.Minute)
			peakRate, peakAt = rate, at
		}
		if degraded {
			if labTrace {
				if businessStalled || l.stats() == now {
					trace("h3_failed", l.kind, "")
				} else {
					trace("h3_degraded", l.kind, "")
				}
			}
			if !s.set(l, alt) {
				continue
			}
			probeInterval = firstRetry
			compareRecovery = alt
			nextProbe = time.Now().Add(probeInterval)
			// A late QUIC packet alone cannot revive a failed round trip.
			closeOld := silentForTwoWindows(l, now, lastProgress)
			if businessStalled {
				closeOld = l.delivered.Load() == delivered
			}
			if closeOld {
				l.close()
				trace("old_closed", l.kind, "")
			} else {
				go s.drainH3(l, alt)
			}
		} else if keep && alt.ack.Load() && alt.usable != nil && alt.usable() && l.active.Load() > 0 && s.current() == l {
			// Retain only this already authenticated H2 for the adjacent checks.
			// No listener or keepalive. Reuse never renews its original deadline.
			if !reused {
				standbyUntil = time.Now().Add(5 * time.Second)
			}
			if time.Now().Before(standbyUntil) {
				standby = alt
				trace("standby_keep", alt.kind, "")
			} else {
				alt.close()
			}
		} else {
			alt.close()
		}
	}
}
func slowAndroidSample(h3, h2 time.Duration) bool {
	if h2 == time.Nanosecond {
		// capacity uses 1 ns for success within a single monotonic clock tick.
		// Only this unmeasurable sample needs a conservative timing floor.
		h2 = 2 * time.Millisecond
	}
	return h2 > 0 && (h3 == 0 || h3 > 4*h2)
}

func (s *selector) retire(l *transportLane) {
	for s.ctx.Err() == nil && l.active.Load() > 0 {
		time.Sleep(250 * time.Millisecond)
	}
	l.close()
	trace("old_closed", l.kind, "")
}

// Positive H2 health is established by the caller. Count all QUIC receive bytes,
// including ACKs, and re-read the counter after the active health check.
func silentForTwoWindows(l *transportLane, initial uint64, since time.Time) bool {
	return time.Since(since) >= time.Second && l.stats() == initial
}

func terminalDialError(e error) bool {
	var a x509.UnknownAuthorityError
	var h x509.HostnameError
	var v x509.CertificateInvalidError
	var typed *Error
	return errors.As(e, &a) || errors.As(e, &h) || errors.As(e, &v) || (errors.As(e, &typed) && (typed.Code == Certificate || typed.Code == Authentication || typed.Code == Configuration))
}
func (s *selector) drainH3(old, backup *transportLane) {
	prev, since := old.stats(), time.Now()
	firstCheck := true
	for s.ctx.Err() == nil && old.active.Load() > 0 {
		time.Sleep(500 * time.Millisecond)
		if n := old.stats(); n != prev {
			prev, since = n, time.Now()
			continue
		}
		if time.Since(since) >= time.Second && backup.usable() && (firstCheck || !s.androidVPN || time.Since(time.Unix(0, old.last.Load())) <= 3*time.Second || old.opening.Load() > 0) {
			// A blocked response can outlive the three-second activity window.
			// Verify once even then. A healthy idle flow needs no repeated probes.
			firstCheck = false
			if s.capacity(old) == 0 && silentForTwoWindows(old, prev, since) && backup.usable() {
				old.close()
				trace("old_closed", old.kind, "")
				return
			}
			prev, since = old.stats(), time.Now()
		}
	}
	old.close()
	trace("old_closed", old.kind, "")
}
