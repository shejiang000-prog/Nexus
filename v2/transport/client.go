// Package transport multiplexes device-authenticated TCP and UDP flows.
package transport

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	quic "github.com/apernet/quic-go"
	"github.com/apernet/quic-go/http3"
	"github.com/shejiang000-prog/Nexus/v2/padding"
	"github.com/shejiang000-prog/Nexus/v2/proof"
	"github.com/shejiang000-prog/Nexus/v2/udp"
	"golang.org/x/net/http2"
)

type Config struct {
	Authority, Endpoint, Mode, HealthPath string
	Roots                                 *x509.CertPool
	ClientHello                           []byte
	Device                                proof.ID
	Sign                                  proof.Sign
	OnState                               func(string)
	Protect                               func(fd int) bool
	Resolve                               func(context.Context, string) ([]netip.Addr, error)
	DisablePadding                        bool
}
type Code uint8

const (
	Configuration Code = iota + 1
	Certificate
	Authentication
	Limit
	Destination
	Interrupted
	OutcomeUnknown
)

type Error struct {
	Code  Code
	Cause error
}

func (e *Error) Error() string { return fmt.Sprintf("Nexus transport %d: %v", e.Code, e.Cause) }
func (e *Error) Unwrap() error { return e.Cause }

type Client struct {
	s      *selector
	cancel context.CancelCauseFunc
	expiry *atomic.Int64
}

func Start(parent context.Context, c Config) (*Client, error) { return start(parent, c, nil) }

// StartPinned enforces a SHA-256 leaf SPKI pin on initial, replacement and recovery connections.
func StartPinned(parent context.Context, c Config, pin []byte) (*Client, error) {
	if len(pin) != 0 && len(pin) != 32 {
		return nil, &Error{Certificate, errors.New("invalid certificate pin")}
	}
	host, _, _ := net.SplitHostPort(c.Authority)
	if net.ParseIP(host) != nil && len(pin) == 0 {
		return nil, &Error{Certificate, errors.New("IP authority requires a certificate pin")}
	}
	return start(parent, c, append([]byte(nil), pin...))
}
func start(parent context.Context, c Config, pin []byte) (*Client, error) {
	a, e := proof.Authority(c.Authority)
	if e != nil || c.Sign == nil {
		return nil, &Error{Configuration, errors.New("authority and signer required")}
	}
	c.Authority = a
	if c.Endpoint == "" {
		c.Endpoint = a
	}
	if _, e = proof.Authority(c.Endpoint); e != nil {
		return nil, &Error{Configuration, e}
	}
	if c.Mode == "" {
		c.Mode = "auto"
	}
	if c.Mode != "auto" && c.Mode != "h2" && c.Mode != "h3" {
		return nil, &Error{Configuration, errors.New("unknown carrier")}
	}
	if c.HealthPath == "" {
		c.HealthPath = "/health.bin"
	}
	u, e := url.ParseRequestURI(c.HealthPath)
	if e != nil || !strings.HasPrefix(c.HealthPath, "/") || strings.HasPrefix(c.HealthPath, "//") || u.IsAbs() {
		return nil, &Error{Configuration, errors.New("invalid health path")}
	}
	ctx, cancel := context.WithCancelCause(parent)
	s := &selector{ctx: ctx, mode: c.Mode, androidVPN: runtime.GOOS == "android" && c.Protect != nil, events: make(chan string, 2)}
	if s.androidVPN {
		s.wake = make(chan struct{}, 1)
	}
	expiry := new(atomic.Int64)
	expiry.Store(-1)
	s.dial = func(ctx context.Context, kind string) (*transportLane, error) {
		trace("dial_start", kind, "")
		l, err := dialLane(ctx, c, kind, pin)
		if err != nil {
			trace("dial_fail", kind, "")
			var typed *Error
			if errors.As(networkError(err), &typed) && typed.Code == Certificate {
				cancel(typed)
			}
		} else {
			trace("dial_ok", kind, "")
			l.wake = s.wake
			l.expiry = expiry
			if kind == "h3" && s.mode == "auto" {
				// Release pending CONNECT requests on failover while established flows drain.
				l.openCtx, l.cancelOpens = context.WithCancel(context.Background())
			}
		}
		return l, err
	}
	l, e := s.initial()
	if cause := context.Cause(ctx); cause != nil {
		cancel(cause)
		if l != nil {
			l.close()
		}
		return nil, networkError(cause)
	}
	if e != nil {
		cancel(e)
		return nil, networkError(e)
	}
	s.lane = l
	trace("selected", l.kind, "")
	s.events <- l.kind
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case kind := <-s.events:
				if c.OnState != nil {
					c.OnState(kind)
				}
			}
		}
	}()
	go func() { <-ctx.Done(); s.current().close() }()
	if c.Mode == "auto" {
		go s.watch()
	}
	return &Client{s: s, cancel: cancel, expiry: expiry}, nil
}
func (c *Client) Stop() { c.cancel(nil); c.s.current().close() }

// SetRecoveryAllowed controls background H3 recovery for this client.
func (c *Client) SetRecoveryAllowed(allowed bool) { c.s.setRecoveryAllowed(allowed) }
func (c *Client) State() string {
	if c.s.ctx.Err() != nil {
		return "stopped"
	}
	return c.s.current().kind
}

type reconnectAttempt struct {
	old     *transportLane
	done    chan struct{}
	err     error
	retryAt time.Time
}

// The session owns the dial. A short-lived caller may leave without cancelling
// other waiters, and a concurrent selector switch always wins over a stale dial.
func (s *selector) redial(a *reconnectAttempt) {
	var next *transportLane
	var err error
	if s.mode == "auto" && a.old.kind == "h2" && time.Since(time.Unix(0, a.old.last.Load())) < 10*time.Minute {
		ctx, cancel := context.WithTimeout(s.ctx, 1500*time.Millisecond)
		next, err = s.dial(ctx, "h2")
		cancel()
	}
	if next == nil && (err == nil || !terminalDialError(err)) {
		next, err = s.initial()
	}
	if err == nil && s.set(a.old, next) {
		// GOAWAY may leave established streams draining.
		go s.retire(a.old)
	}
	s.mu.Lock()
	if err != nil && s.lane == a.old {
		a.err = networkError(err)
		a.retryAt = time.Now().Add(250 * time.Millisecond)
	} else if s.reconnect == a {
		s.reconnect = nil
	}
	close(a.done)
	s.mu.Unlock()
}

func (c *Client) acquire(ctx context.Context, business bool) (*transportLane, error) {
	s := c.s
	for {
		s.mu.Lock()
		if s.ctx.Err() != nil {
			s.mu.Unlock()
			return nil, networkError(context.Cause(s.ctx))
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return nil, networkError(err)
		}
		l := s.lane
		if l.usable() {
			if business {
				l.active.Add(1)
				l.opening.Add(1)
				l.submit()
			}
			s.mu.Unlock()
			return l, nil
		}
		a := s.reconnect
		if a == nil || a.old != l || (a.err != nil && !time.Now().Before(a.retryAt)) {
			a = &reconnectAttempt{old: l, done: make(chan struct{})}
			s.reconnect = a
			go s.redial(a)
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, networkError(ctx.Err())
		case <-s.ctx.Done():
			return nil, networkError(context.Cause(s.ctx))
		case <-a.done:
			if a.err != nil {
				return nil, a.err
			}
		}
	}
}
func networkError(e error) error {
	var a x509.UnknownAuthorityError
	var h x509.HostnameError
	var inv x509.CertificateInvalidError
	if errors.As(e, &a) || errors.As(e, &h) || errors.As(e, &inv) {
		return &Error{Certificate, e}
	}
	var typed *Error
	if errors.As(e, &typed) {
		return e
	}
	return &Error{Interrupted, e}
}
func dialLane(ctx context.Context, c Config, kind string, pin []byte) (*transportLane, error) {
	return dialEndpoint(ctx, c, func(ctx context.Context, peer netip.AddrPort) (*transportLane, error) {
		return dialAddress(ctx, c, kind, peer, pin)
	})
}
func dialAddress(ctx context.Context, c Config, kind string, peer netip.AddrPort, pin []byte) (_ *transportLane, err error) {
	name, _, _ := net.SplitHostPort(c.Authority)
	l := &transportLane{authority: c.Authority, kind: kind, health: "https://" + c.Authority + c.HealthPath, disablePad: c.DisablePadding}
	var export proof.Exporter
	defer func() {
		if err != nil && l.close != nil {
			l.close()
		}
	}()
	if kind == "h2" {
		sock, e := dialTCP(ctx, peer.String(), name, c.ClientHello, c.Roots, c.Protect, pin)
		if e != nil {
			return nil, e
		}
		l.close = sync.OnceFunc(func() { sock.Close() })
		state := sock.ConnectionState()
		export = state.ExportKeyingMaterial
		base := &http.Transport{MaxResponseHeaderBytes: 262144, HTTP2: &http.HTTP2Config{MaxEncoderHeaderTableSize: 1, MaxDecoderHeaderTableSize: 65536, MaxReceiveBufferPerStream: 6291456, MaxReceiveBufferPerConnection: 15663105}}
		if runtime.GOOS == "android" {
			// Release unused sockets before peer keepalives can keep waking the radio.
			// acquire reconnects on demand; open streams never start the idle timer.
			base.IdleConnTimeout = 15 * time.Second
		}
		tr, e := http2.ConfigureTransports(base)
		if e != nil {
			return nil, e
		}
		h, e := tr.NewClientConn(sock)
		if e != nil {
			return nil, e
		}
		l.usable = h.CanTakeNewRequest
		l.round = h.RoundTrip
	} else {
		q, closeAll, signals, e := dialQUIC(ctx, net.UDPAddrFromAddrPort(peer), name, c.Roots, c.Protect, pin)
		if e != nil {
			return nil, e
		}
		l.close = sync.OnceFunc(closeAll)
		l.dead = q.Context().Done()
		l.usable = func() bool { return q.Context().Err() == nil }
		l.stats = func() uint64 { return q.ConnectionStats().BytesReceived }
		l.srtt = func() time.Duration { return q.ConnectionStats().SmoothedRTT }
		l.minRTT = func() time.Duration { return q.ConnectionStats().MinRTT }
		l.packets, l.interactive = signals.packets, signals.interactive
		export = q.ExportKeyingMaterial
		l.h3 = (&http3.Transport{MaxResponseHeaderBytes: 262144, EnableDatagrams: true}).NewClientConn(q)
		l.round = l.h3.RoundTrip
	}
	secret, e := proof.Secret(c.Authority, export)
	if e != nil {
		return nil, e
	}
	l.proof, e = proof.Create(secret, c.Device, c.Sign)
	if e != nil {
		return nil, &Error{Authentication, e}
	}
	return l, nil
}
func (l *transportLane) headers(r *http.Request) {
	r.Header = make(http.Header)
	r.Header.Set("User-Agent", "")
	if l.kind == "h3" {
		// Keep streams at the same urgency incremental (round robin).
		r.Header.Set("Priority", "u=3, i")
	}
	if !l.ack.Load() {
		r.Header.Set("Proxy-Authorization", l.proof)
	}
}

// AccountExpiry is -1 until an authenticated response supplies a deadline; zero means unlimited.
func (c *Client) AccountExpiry() int64 { return c.expiry.Load() }

// Confirm verifies the current device on demand without marking the carrier as busy.
func (c *Client) Confirm() (result error) {
	l, err := c.acquire(c.s.ctx, false)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(c.s.ctx, 3*time.Second)
	defer cancel()
	phase := "confirm_head"
	if labTrace {
		trace("confirm_head_start", l.kind, "")
		defer func() {
			if result != nil {
				trace(phase+"_fail", l.kind, "")
			} else {
				trace(phase+"_ok", l.kind, "")
			}
		}()
	}
	resp, err := l.healthHead(ctx)
	if err != nil {
		return networkError(err)
	}
	if resp.StatusCode == 200 && resp.Header.Get("Proxy-Authentication-Info") == "" {
		// Older nodes serve a public file. Only an acknowledged CONNECT proves identity.
		if labTrace {
			trace("confirm_head_legacy", l.kind, "")
			phase = "confirm_legacy"
		}
		a, err := l.openUDP(ctx, "1.1.1.1:53", false, nil)
		if err != nil {
			return err
		}
		return a.Close()
	}
	return l.accepted(resp)
}
func (l *transportLane) healthHead(ctx context.Context) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, l.health, nil)
	if err != nil {
		return nil, err
	}
	l.healthHeaders(req)
	resp, err := l.round(req)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	return resp, nil
}
func (l *transportLane) healthHeaders(r *http.Request) {
	l.headers(r)
	// Ordinary GETs on this same connection still belong to the website.
	r.Header.Set("Proxy-Authorization", l.proof)
}
func (l *transportLane) accepted(r *http.Response) error {
	if r.StatusCode >= 200 && r.StatusCode < 300 && r.Header.Get("Proxy-Authentication-Info") == "Nexus2" {
		if value := r.Header.Get("Nexus-Account-Expires"); value != "" {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || n < 0 {
				return &Error{Authentication, errors.New("invalid authenticated account expiry")}
			}
			l.expiry.Store(n)
		}
		if v := r.Header.Get(padding.Header); v == padding.RespCap || v == padding.RespDown {
			l.peerPad.Store(true)
		}
		l.ack.Store(true)
		return nil
	}
	code := Authentication
	switch r.StatusCode {
	case 403, 502, 504:
		code = Destination
	case 429, 503:
		code = Limit
	}
	return &Error{code, errors.New("request rejected (" + strconv.Itoa(r.StatusCode) + ")")}
}

type stream struct {
	in    io.Reader
	out   io.Writer
	pw    *io.PipeWriter
	close func()
	l     *transportLane
}

func (s *stream) pipeWriter() *io.PipeWriter {
	if s.pw != nil {
		return s.pw
	}
	pw, _ := s.out.(*io.PipeWriter)
	return pw
}

func (s *stream) Read(p []byte) (int, error) {
	var start time.Time
	if s.l.kind == "h3" {
		start = time.Now()
	}
	n, e := s.in.Read(p)
	if e != nil {
		if pw := s.pipeWriter(); pw != nil {
			pw.CloseWithError(io.ErrClosedPipe)
		}
		if errors.Is(e, padding.ErrProtocol) && s.close != nil {
			s.Close()
		}
	}
	if n > 0 {
		// The selector treats a change in delivered as the signal and then reads the
		// stall count and the time of the read, so publish those first: new bytes
		// with an old time would arm a stale pause deadline and cost a needless probe.
		if !start.IsZero() {
			if time.Since(start) >= 10*time.Millisecond {
				s.l.stalledReads.Add(1)
			}
		}
		s.l.business()
		if s.l.kind == "h3" {
			s.l.delivered.Add(uint64(n))
		}
	}
	return n, e
}
func (s *stream) Write(p []byte) (int, error) {
	n, e := s.out.Write(p)
	if n > 0 {
		s.l.submit()
	}
	return n, e
}
func (s *stream) CloseWrite() error {
	if pw := s.pipeWriter(); pw != nil {
		return pw.Close()
	}
	return nil
}
func (s *stream) Close() error { s.close(); return nil }

// initial is optional optimistic data. No automatic replay is performed.
func (c *Client) DialTCP(ctx context.Context, target string, initial []byte) (io.ReadWriteCloser, error) {
	a, e := proof.Authority(target)
	if e != nil || len(initial) > 16384 {
		return nil, &Error{Configuration, errors.New("invalid target or initial length")}
	}
	l, e := c.acquire(ctx, true)
	if e != nil {
		return nil, e
	}
	defer l.opening.Add(-1)
	var port string
	if labTrace {
		_, port, _ = net.SplitHostPort(a)
		trace("tcp_start", l.kind, port)
	}
	ctx, cancel := context.WithCancel(ctx)
	if l.openCtx != nil {
		stop := context.AfterFunc(l.openCtx, cancel)
		defer stop()
	}
	pr, pw := io.Pipe()
	req := (&http.Request{Method: "CONNECT", Host: a, URL: &url.URL{Scheme: "https", Host: a}, Body: pr, ContentLength: -1}).WithContext(ctx)
	l.headers(req)
	padUp := !l.disablePad && l.peerPad.Load()
	if !l.disablePad {
		if padUp {
			req.Header.Set(padding.Header, padding.ReqBoth)
		} else {
			req.Header.Set(padding.Header, padding.ReqDown)
		}
	}
	var out io.Writer = pw
	if padUp {
		out = padding.NewWriter(pw)
	}
	done := make(chan error, 1)
	if len(initial) > 0 {
		data := append([]byte(nil), initial...)
		go func() { _, e := out.Write(data); done <- e }()
	}
	resp, e := l.round(req)
	if e == nil {
		e = l.accepted(resp)
	}
	if e == nil && !l.disablePad {
		if v := resp.Header.Get(padding.Header); v != "" && v != padding.RespCap && v != padding.RespDown {
			e = &Error{Interrupted, padding.ErrProtocol}
		}
	}
	if e != nil {
		cancel()
		pr.Close()
		pw.Close()
		if resp != nil {
			resp.Body.Close()
		}
		l.active.Add(-1)
		if len(initial) > 0 && resp == nil {
			return nil, &Error{OutcomeUnknown, e}
		}
		return nil, networkError(e)
	}
	http3.NexusKeepTunnelAlive(ctx, resp.Body)
	trace("tcp_open", l.kind, port)
	var in io.Reader = resp.Body
	if !l.disablePad && resp.Header.Get(padding.Header) == padding.RespDown {
		in = padding.NewReader(resp.Body)
	}
	s := &stream{in: in, out: out, pw: pw, l: l}
	s.close = sync.OnceFunc(func() { cancel(); pw.Close(); pr.Close(); resp.Body.Close(); l.active.Add(-1) })
	if len(initial) > 0 {
		select {
		case e = <-done:
		case <-ctx.Done():
			e = ctx.Err()
		}
		if e != nil {
			s.Close()
			return nil, networkError(e)
		}
	}
	return s, nil
}

type Association struct {
	a   *udp.Association
	l   *transportLane
	dns bool
}

func (a *Association) ReadPacket() ([]byte, error) {
	p, e := a.a.ReadPacket()
	if e == nil {
		a.l.business() // before delivered, as in stream.Read
		if a.l.kind == "h3" {
			a.l.delivered.Add(uint64(max(1, len(p))))
		}
		if labTrace && a.dns {
			trace("dns_read", a.l.kind, "53")
		}
	}
	return p, e
}
func (a *Association) WritePacket(p []byte) error {
	if a.l.interactive != nil && !a.dns && udp.InteractiveSize(len(p)) {
		a.l.interactive()
	}
	e := a.a.WritePacket(p)
	if e == nil {
		a.l.submit()
		if labTrace && a.dns {
			trace("dns_write", a.l.kind, "53")
		}
	}
	return e
}
func (a *Association) Close() error { return a.a.Close() }
func (c *Client) OpenUDP(ctx context.Context, target string) (*Association, error) {
	return c.openUDP(ctx, target, nil)
}

// OpenInteractiveUDP submits a small first packet once, with CONNECT, just
// like tunnel DNS. A lost response is OutcomeUnknown, never a replay.
func (c *Client) OpenInteractiveUDP(ctx context.Context, target string, first []byte) (*Association, error) {
	if !udp.InteractiveSize(len(first)) {
		return nil, &Error{Configuration, errors.New("invalid interactive datagram length")}
	}
	frame, err := udp.DatagramCapsule(first)
	if err != nil {
		return nil, err
	}
	return c.openUDP(ctx, target, frame)
}

func (c *Client) openUDP(ctx context.Context, target string, frame []byte) (*Association, error) {
	a, e := proof.Authority(target)
	if e != nil {
		return nil, &Error{Configuration, e}
	}
	l, e := c.acquire(ctx, true)
	if e != nil {
		return nil, e
	}
	defer l.opening.Add(-1)
	return l.openUDP(ctx, a, true, frame)
}
func (l *transportLane) openUDP(ctx context.Context, a string, business bool, frame []byte) (*Association, error) {
	release := func() {
		if business {
			l.active.Add(-1)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	if business && l.openCtx != nil {
		stop := context.AfterFunc(l.openCtx, cancel)
		defer stop()
	}
	h, p, _ := net.SplitHostPort(a)
	authority := l.authority
	req, e := http.NewRequestWithContext(ctx, "CONNECT", "https://"+authority+udp.Path+url.PathEscape(h)+"/"+p+"/", nil)
	if e != nil {
		cancel()
		release()
		return nil, e
	}
	l.headers(req)
	req.Header.Set("Capsule-Protocol", "?1")
	if l.kind == "h3" {
		if p == "53" {
			req.Header.Set("Priority", "u=0, i")
		} else if frame != nil {
			req.Header.Set("Priority", "u=2, i")
		}
	}
	var r io.Reader
	var w io.Writer
	var d udp.Datagrams
	var resp *http.Response
	closeStream := func() {}
	if l.h3 != nil {
		select {
		case <-ctx.Done():
			e = ctx.Err()
		case <-l.h3.ReceivedSettings():
		}
		if e == nil && !l.h3.Settings().EnableExtendedConnect {
			e = errors.New("H3 extended CONNECT unavailable")
		}
		if e == nil {
			var s *http3.RequestStream
			s, e = l.h3.OpenRequestStream(ctx)
			if e == nil {
				closeStream = func() { s.CancelRead(0); s.Close() }
				stop := context.AfterFunc(ctx, func() { s.CancelRead(0); s.CancelWrite(0) })
				defer stop()
				req.Proto = "connect-udp"
				e = s.SendRequestHeader(req)
				if e == nil && frame != nil {
					if p == "53" {
						trace("dns_first_submit", l.kind, p)
					}
					_, e = s.Write(frame)
				}
				if e == nil {
					resp, e = s.ReadResponse()
				}
				r = s
				w = s
				if l.h3.Settings().EnableDatagrams {
					d = s
				}
			}
		}
	} else {
		pr, pw := io.Pipe()
		req.Body = pr
		if frame != nil {
			if p == "53" {
				trace("dns_first_submit", l.kind, p)
			}
			req.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(frame), pr), pr}
		}
		req.ContentLength = -1
		req.Host = a
		req.URL = &url.URL{Scheme: "https", Host: a}
		req.Header.Set(udp.H2FlowHeader, "udp")
		resp, e = l.round(req)
		closeStream = func() {
			pw.Close()
			pr.Close()
			if resp != nil {
				resp.Body.Close()
			}
		}
		w = pw
		if resp != nil {
			r = resp.Body
		}
	}
	if e == nil {
		e = l.accepted(resp)
		if e == nil && resp.Header.Get("Capsule-Protocol") != "?1" {
			e = errors.New("capsule negotiation failed")
		}
	}
	if e != nil {
		cancel()
		closeStream()
		release()
		if frame != nil && resp == nil {
			return nil, &Error{OutcomeUnknown, e}
		}
		return nil, networkError(e)
	}
	if business {
		http3.NexusKeepTunnelAlive(ctx, resp.Body)
		trace("udp_open", l.kind, p)
		if frame != nil && p == "53" {
			trace("dns_write_accepted", l.kind, p)
		}
	}
	channel := udp.New(ctx, r, w, d, func(e error) bool { var x *quic.DatagramTooLargeError; return errors.As(e, &x) }, func() { cancel(); closeStream(); release() })
	return &Association{channel, l, p == "53"}, nil
}
