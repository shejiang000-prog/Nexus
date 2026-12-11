// Reproducible TLS-in-TLS wire-length measurement harness for Nexus V2 padding.
// Captures real outer TLS 1.3 record lengths (H2) and QUIC packet lengths (H3)
// alongside exact inner TLS 1.3 handshake record lengths, plus 10 MiB download
// wire overhead.
package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shejiang000-prog/Nexus/v2/proof"
	"github.com/shejiang000-prog/Nexus/v2/transport"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func genSelfSignedCert(cn, dnsName string) (pemCert, pemKey []byte, tlsCert tls.Certificate, pool *x509.CertPool) {
	key := must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		DNSNames:              []string{dnsName},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(2 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der := must(x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key))
	pemCert = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	pk := must(x509.MarshalPKCS8PrivateKey(key))
	pemKey = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk})
	tlsCert = must(tls.X509KeyPair(pemCert, pemKey))
	pool = x509.NewCertPool()
	pool.AppendCertsFromPEM(pemCert)
	return
}

// wireTap captures outer TLS record lengths (for TCP/H2) or outer QUIC UDP
// datagram lengths (for UDP/H3) during each active tunnel window.
type wireTap struct {
	mu      sync.Mutex
	active  bool
	upRecs  []int
	dnRecs  []int
	upBytes int64
	dnBytes int64
}

func (t *wireTap) startWindow() {
	t.mu.Lock()
	t.active = true
	t.upRecs = t.upRecs[:0]
	t.dnRecs = t.dnRecs[:0]
	t.upBytes = 0
	t.dnBytes = 0
	t.mu.Unlock()
}

func (t *wireTap) stopWindow() (upRecs, dnRecs []int, upBytes, dnBytes int64) {
	t.mu.Lock()
	t.active = false
	upRecs = append([]int(nil), t.upRecs...)
	dnRecs = append([]int(nil), t.dnRecs...)
	upBytes = t.upBytes
	dnBytes = t.dnBytes
	t.mu.Unlock()
	return
}

func (t *wireTap) record(dir string, size int) {
	t.mu.Lock()
	if t.active {
		if dir == "up" {
			t.upBytes += int64(size)
			if len(t.upRecs) < 10 {
				t.upRecs = append(t.upRecs, size)
			}
		} else {
			t.dnBytes += int64(size)
			if len(t.dnRecs) < 10 {
				t.dnRecs = append(t.dnRecs, size)
			}
		}
	}
	t.mu.Unlock()
}

// tlsRecordParser incrementally parses 5-byte TLS record headers on a raw TCP stream.
type tlsRecordParser struct {
	buf []byte
	tap *wireTap
	dir string
}

func (p *tlsRecordParser) feed(data []byte) {
	p.buf = append(p.buf, data...)
	for len(p.buf) >= 5 {
		recType := p.buf[0]
		recLen := int(binary.BigEndian.Uint16(p.buf[3:5]))
		total := 5 + recLen
		if len(p.buf) < total {
			return
		}
		if recType == 0x17 { // TLS 1.3 ApplicationData
			p.tap.record(p.dir, total)
		}
		p.buf = p.buf[total:]
	}
}

func startTCPTap(targetAddr string, tap *wireTap) (string, func()) {
	ln := must(net.Listen("tcp4", "127.0.0.1:0"))
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(client net.Conn) {
				defer client.Close()
				server, err := net.Dial("tcp4", targetAddr)
				if err != nil {
					return
				}
				defer server.Close()
				var wg sync.WaitGroup
				wg.Add(2)
				relay := func(dst, src net.Conn, dir string) {
					defer wg.Done()
					parser := &tlsRecordParser{tap: tap, dir: dir}
					buf := make([]byte, 32768)
					for {
						n, err := src.Read(buf)
						if n > 0 {
							parser.feed(buf[:n])
							if _, werr := dst.Write(buf[:n]); werr != nil {
								return
							}
						}
						if err != nil {
							return
						}
					}
				}
				go relay(server, client, "up")
				go relay(client, server, "dn")
				wg.Wait()
			}(c)
		}
	}()
	return ln.Addr().String(), func() { ln.Close() }
}

func startUDPTap(targetAddr string, tap *wireTap) (string, func()) {
	front := must(net.ListenPacket("udp4", "127.0.0.1:0"))
	target := must(net.ResolveUDPAddr("udp4", targetAddr))
	back := must(net.DialUDP("udp4", nil, target))
	var clientAddr atomic.Pointer[net.UDPAddr]
	var closed atomic.Bool
	go func() {
		buf := make([]byte, 65535)
		for {
			n, addr, err := front.ReadFrom(buf)
			if err != nil {
				return
			}
			if ua, ok := addr.(*net.UDPAddr); ok {
				clientAddr.Store(ua)
			}
			// Filter out tiny QUIC ACK-only packets (<= 60 bytes) from first-10 record list,
			// while counting all wire bytes in upBytes.
			tap.mu.Lock()
			if tap.active {
				tap.upBytes += int64(n)
				if n > 60 && len(tap.upRecs) < 10 {
					tap.upRecs = append(tap.upRecs, n)
				}
			}
			tap.mu.Unlock()
			_, _ = back.Write(buf[:n])
		}
	}()
	go func() {
		buf := make([]byte, 65535)
		for {
			n, err := back.Read(buf)
			if err != nil {
				return
			}
			tap.mu.Lock()
			if tap.active {
				tap.dnBytes += int64(n)
				if n > 60 && len(tap.dnRecs) < 10 {
					tap.dnRecs = append(tap.dnRecs, n)
				}
			}
			tap.mu.Unlock()
			if ua := clientAddr.Load(); ua != nil && !closed.Load() {
				_, _ = front.WriteTo(buf[:n], ua)
			}
		}
	}()
	return front.LocalAddr().String(), func() {
		closed.Store(true)
		front.Close()
		back.Close()
	}
}

// innerRecordConn wraps a client-side tunnel stream to capture the exact inner
// TLS 1.3 record sizes written (uplink) and read (downlink).
type innerRecordConn struct {
	rwc     io.ReadWriteCloser
	mu      sync.Mutex
	upBuf   []byte
	dnBuf   []byte
	upRecs  []int
	dnRecs  []int
	upBytes int64
	dnBytes int64
	// Track each Write call size on uplink and server handshake flight on downlink.
	upWrites []int
}

func (c *innerRecordConn) parse(buf *[]byte, recs *[]int, data []byte) {
	*buf = append(*buf, data...)
	for len(*buf) >= 5 {
		recLen := int(binary.BigEndian.Uint16((*buf)[3:5]))
		total := 5 + recLen
		if len(*buf) < total {
			return
		}
		if len(*recs) < 10 {
			*recs = append(*recs, total)
		}
		*buf = (*buf)[total:]
	}
}

func (c *innerRecordConn) Read(p []byte) (int, error) {
	n, err := c.rwc.Read(p)
	if n > 0 {
		c.mu.Lock()
		c.dnBytes += int64(n)
		c.parse(&c.dnBuf, &c.dnRecs, p[:n])
		c.mu.Unlock()
	}
	return n, err
}

func (c *innerRecordConn) Write(p []byte) (int, error) {
	n, err := c.rwc.Write(p)
	if n > 0 {
		c.mu.Lock()
		c.upBytes += int64(n)
		if len(c.upWrites) < 10 {
			c.upWrites = append(c.upWrites, n)
		}
		c.parse(&c.upBuf, &c.upRecs, p[:n])
		c.mu.Unlock()
	}
	return n, err
}

func (c *innerRecordConn) Close() error                       { return c.rwc.Close() }
func (c *innerRecordConn) LocalAddr() net.Addr                { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1} }
func (c *innerRecordConn) RemoteAddr() net.Addr               { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 443} }
func (c *innerRecordConn) SetDeadline(time.Time) error        { return nil }
func (c *innerRecordConn) SetReadDeadline(time.Time) error    { return nil }
func (c *innerRecordConn) SetWriteDeadline(time.Time) error   { return nil }

func startOriginHTTPS() (addr string, pool *x509.CertPool, stop func()) {
	_, _, cert, pool := genSelfSignedCert("Origin TLS13", "origin.test")
	ln := must(net.Listen("tcp4", "127.0.0.1:0"))
	tln := tls.NewListener(ln, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
		MaxVersion:   tls.VersionTLS13,
	})
	pageBody := make([]byte, 2048)
	for i := range pageBody {
		pageBody[i] = byte('a' + (i % 26))
	}
	bulkBody := make([]byte, 10*1024*1024)
	for i := range bulkBody {
		bulkBody[i] = byte(i)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Length", strconv.Itoa(len(pageBody)))
		_, _ = w.Write(pageBody)
	})
	mux.HandleFunc("/10mb", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(bulkBody)))
		_, _ = w.Write(bulkBody)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(tln) }()
	return ln.Addr().String(), pool, func() { srv.Close(); ln.Close() }
}

func startNexusNode(nodeBin, originAddr string, disablePad bool) (authority, endpoint string, roots *x509.CertPool, id proof.ID, sign proof.Sign, stop func()) {
	dir := must(os.MkdirTemp("", "nexus-padeval-*"))
	site := filepath.Join(dir, "site")
	must(0, os.Mkdir(site, 0700))
	pemCert, pemKey, _, roots := genSelfSignedCert("Nexus Node", "nexus.test")
	crtPath := filepath.Join(dir, "server.pem")
	keyPath := filepath.Join(dir, "server.key")
	must(0, os.WriteFile(crtPath, pemCert, 0600))
	must(0, os.WriteFile(keyPath, pemKey, 0600))

	ln := must(net.Listen("tcp4", "127.0.0.1:0"))
	endpoint = ln.Addr().String()
	ln.Close()
	_, port, _ := net.SplitHostPort(endpoint)
	authority = net.JoinHostPort("nexus.test", port)

	dkey := must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	id = proof.ID{1, 2, 3, 4}
	sign = func(m []byte) ([]byte, error) {
		h := sha256.Sum256(m)
		r, s, err := ecdsa.Sign(rand.Reader, dkey, h[:])
		if err != nil {
			return nil, err
		}
		return append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...), nil
	}

	type M = map[string]any
	handler := M{
		"handler":         "nexus",
		"authority":       authority,
		"device_keys":     M{hex.EncodeToString(id[:]): hex.EncodeToString(elliptic.MarshalCompressed(dkey.Curve, dkey.X, dkey.Y))},
		"allow_exact":     []string{originAddr},
		"disable_padding": disablePad,
	}
	node := M{
		"listen":                []string{endpoint},
		"automatic_https":       M{"disable": true},
		"tls_connection_policies": []M{{"protocol_min": "tls1.3"}},
		"routes": []M{{"handle": []M{
			handler,
			{"handler": "file_server", "root": site},
		}}},
	}
	cfg := M{
		"admin": M{"disabled": true},
		"apps": M{
			"tls":  M{"certificates": M{"load_files": []M{{"certificate": crtPath, "key": keyPath}}}},
			"http": M{"servers": M{"lab": node}, "grace_period": "100ms"},
		},
	}
	cfgPath := filepath.Join(dir, "node.json")
	must(0, os.WriteFile(cfgPath, must(json.Marshal(cfg)), 0600))
	cmd := exec.Command(nodeBin, "run", "--config", cfgPath)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+dir, "XDG_DATA_HOME="+dir, "XDG_CONFIG_HOME="+dir)
	must(0, cmd.Start())

	deadline := time.Now().Add(8 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp4", endpoint, 100*time.Millisecond)
		if err == nil {
			c.Close()
			ready = true
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !ready {
		_ = cmd.Process.Kill()
		panic("nexus-node failed to become ready")
	}
	return authority, endpoint, roots, id, sign, func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = os.RemoveAll(dir)
	}
}

func joinInts(s []int) string {
	parts := make([]string, len(s))
	for i, v := range s {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ";")
}

func runHTTPSOnce(ctx context.Context, client *transport.Client, originAddr string, originRoots *x509.CertPool, path string, x25519Only bool) (inner *innerRecordConn, handshakeDn int, bodyBytes int, err error) {
	stream, err := client.DialTCP(ctx, originAddr, nil)
	if err != nil {
		return nil, 0, 0, err
	}
	defer stream.Close()
	inner = &innerRecordConn{rwc: stream}
	tlsCfg := &tls.Config{
		ServerName: "origin.test",
		RootCAs:    originRoots,
		MinVersion: tls.VersionTLS13,
		MaxVersion: tls.VersionTLS13,
	}
	if x25519Only {
		tlsCfg.CurvePreferences = []tls.CurveID{tls.X25519}
	}
	tc := tls.Client(inner, tlsCfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		return inner, 0, 0, err
	}
	inner.mu.Lock()
	handshakeDn = int(inner.dnBytes)
	inner.mu.Unlock()
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: origin.test\r\nConnection: close\r\n\r\n", path)
	if _, err := io.WriteString(tc, req); err != nil {
		return inner, handshakeDn, 0, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(tc), &http.Request{Method: "GET"})
	if err != nil {
		return inner, handshakeDn, 0, err
	}
	n, err := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	_ = tc.Close()
	return inner, handshakeDn, int(n), err
}

func main() {
	nodeBin := flag.String("node", os.Getenv("LAB_NODE"), "path to nexus-node binary")
	outDir := flag.String("out", ".", "output directory for CSVs")
	tunnels := flag.Int("tunnels", 220, "number of TLS 1.3 tunnels per carrier/mode")
	x25519Only := flag.Bool("x25519", false, "restrict inner TLS 1.3 to X25519 only (single-packet ClientHello)")
	flag.Parse()

	if *nodeBin == "" {
		panic("provide --node or LAB_NODE")
	}
	must(0, os.MkdirAll(*outDir, 0755))

	originAddr, originRoots, stopOrigin := startOriginHTTPS()
	defer stopOrigin()

	samplesFile := must(os.Create(filepath.Join(*outDir, "tunnels.csv")))
	defer samplesFile.Close()
	sw := csv.NewWriter(samplesFile)
	must(0, sw.Write([]string{
		"carrier", "mode", "tunnel_id",
		"in_up_0", "in_dn_0", "in_dn_flight",
		"in_up_recs", "in_dn_recs",
		"out_up_recs", "out_dn_recs",
		"in_up_bytes", "in_dn_bytes",
		"out_up_bytes", "out_dn_bytes",
		"elapsed_ms",
	}))

	bulkFile := must(os.Create(filepath.Join(*outDir, "bulk10mb.csv")))
	defer bulkFile.Close()
	bw := csv.NewWriter(bulkFile)
	must(0, bw.Write([]string{
		"carrier", "mode", "body_bytes",
		"in_up_bytes", "in_dn_bytes",
		"out_up_bytes", "out_dn_bytes",
		"elapsed_ms",
	}))

	for _, carrier := range []string{"h2", "h3"} {
		for _, mode := range []string{"unpadded", "padded"} {
			disablePad := (mode == "unpadded")
			authority, nodeEndpoint, roots, id, sign, stopNode := startNexusNode(*nodeBin, originAddr, disablePad)

			tap := &wireTap{}
			var tapEndpoint string
			var stopTap func()
			if carrier == "h2" {
				tapEndpoint, stopTap = startTCPTap(nodeEndpoint, tap)
			} else {
				tapEndpoint, stopTap = startUDPTap(nodeEndpoint, tap)
			}

			ctx := context.Background()
			cl := must(transport.Start(ctx, transport.Config{
				Authority:      authority,
				Endpoint:       tapEndpoint,
				Mode:           carrier,
				Device:         id,
				Roots:          roots,
				Sign:           sign,
				DisablePadding: disablePad,
			}))
			if err := cl.Confirm(); err != nil {
				panic(fmt.Sprintf("%s/%s Confirm: %v", carrier, mode, err))
			}

			// Warm up 2 connections so server caches/pools and QUIC PMTUD settle.
			for range 2 {
				_, _, _, err := runHTTPSOnce(ctx, cl, originAddr, originRoots, "/page", *x25519Only)
				if err != nil {
					panic(fmt.Sprintf("%s/%s warmup: %v", carrier, mode, err))
				}
			}
			time.Sleep(15 * time.Millisecond)

			for i := 0; i < *tunnels; i++ {
				tap.startWindow()
				t0 := time.Now()
				inner, handshakeDn, n, err := runHTTPSOnce(ctx, cl, originAddr, originRoots, "/page", *x25519Only)
				elapsed := float64(time.Since(t0).Microseconds()) / 1000.0
				// Brief drain so final FIN/RST/ACK settles before next tunnel window.
				time.Sleep(2 * time.Millisecond)
				outUp, outDn, outUpB, outDnB := tap.stopWindow()
				if err != nil || n != 2048 {
					panic(fmt.Sprintf("%s/%s tunnel %d failed: n=%d err=%v", carrier, mode, i, n, err))
				}
				inUp0 := 0
				if len(inner.upRecs) > 0 {
					inUp0 = inner.upRecs[0]
				}
				inDn0 := 0
				if len(inner.dnRecs) > 0 {
					inDn0 = inner.dnRecs[0]
				}
				inDnFlight := handshakeDn
				must(0, sw.Write([]string{
					carrier, mode, strconv.Itoa(i),
					strconv.Itoa(inUp0), strconv.Itoa(inDn0), strconv.Itoa(inDnFlight),
					joinInts(inner.upRecs), joinInts(inner.dnRecs),
					joinInts(outUp), joinInts(outDn),
					strconv.FormatInt(inner.upBytes, 10), strconv.FormatInt(inner.dnBytes, 10),
					strconv.FormatInt(outUpB, 10), strconv.FormatInt(outDnB, 10),
					fmt.Sprintf("%.3f", elapsed),
				}))
			}
			sw.Flush()

			// 10 MiB download overhead check.
			time.Sleep(20 * time.Millisecond)
			tap.startWindow()
			t0 := time.Now()
			inner, _, n, err := runHTTPSOnce(ctx, cl, originAddr, originRoots, "/10mb", *x25519Only)
			elapsed := float64(time.Since(t0).Microseconds()) / 1000.0
			time.Sleep(20 * time.Millisecond)
			_, _, outUpB, outDnB := tap.stopWindow()
			if err != nil || n != 10*1024*1024 {
				panic(fmt.Sprintf("%s/%s 10mb failed: n=%d err=%v", carrier, mode, n, err))
			}
			must(0, bw.Write([]string{
				carrier, mode, strconv.Itoa(n),
				strconv.FormatInt(inner.upBytes, 10), strconv.FormatInt(inner.dnBytes, 10),
				strconv.FormatInt(outUpB, 10), strconv.FormatInt(outDnB, 10),
				fmt.Sprintf("%.3f", elapsed),
			}))
			bw.Flush()

			cl.Stop()
			stopTap()
			stopNode()
			fmt.Fprintf(os.Stderr, "done %s/%s (%d tunnels + 10MiB)\n", carrier, mode, *tunnels)
		}
	}
}
