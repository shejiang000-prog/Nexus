//go:build nexuslab && linux

// Single synthetic client for failover.py. Never install packet filters outside its netns.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/shejiang000-prog/Nexus/v2/transport"
	"golang.org/x/sys/unix"
)

func must[T any](v T, e error) T {
	if e != nil {
		panic(e)
	}
	return v
}
func clock() int64 {
	var t unix.Timespec
	if e := unix.ClockGettime(unix.CLOCK_BOOTTIME, &t); e != nil {
		panic(e)
	}
	return t.Nano()
}
func event(k string) { fmt.Printf("%d\t%s\t\t\n", clock(), k) }
func filter(direction string) {
	// Enforce the disposable topology, even if someone invokes the binary manually.
	netif := must(net.InterfaceByName("m5c"))
	addrs := must(netif.Addrs())
	if len(addrs) == 0 || addrs[0].String() != "192.0.2.1/30" {
		panic("wrong test namespace")
	}
	for _, side := range []string{"down", "up"} {
		script := "delete table inet matrix\nadd table inet matrix\n"
		args := []string{"nft", "-f", "-"}
		dev, port := "m5c", "sport"
		if side == "up" {
			args = append([]string{"nsenter", "-n", "-t", os.Getenv("M5_PEER"), "--"}, args...)
			dev, port = "m5s", "dport"
		}
		if direction == side || direction == "both" {
			script += "add chain inet matrix in { type filter hook input priority 0; }\nadd rule inet matrix in iifname " + dev + " udp " + port + " 31443 counter drop\n"
		}
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Stdin = strings.NewReader(script)
		must(cmd.CombinedOutput())
	}
}

func dropped(direction string) uint64 {
	args := []string{"nft", "--json", "list", "chain", "inet", "matrix", "in"}
	if direction != "down" {
		args = append([]string{"nsenter", "-n", "-t", os.Getenv("M5_PEER"), "--"}, args...)
	}
	var table struct {
		Entries []struct {
			Rule struct {
				Expr []struct {
					Counter *struct{ Packets uint64 }
				}
			}
		} `json:"nftables"`
	}
	if err := json.Unmarshal(must(exec.Command(args[0], args[1:]...).Output()), &table); err != nil {
		panic(err)
	}
	for _, entry := range table.Entries {
		for _, expr := range entry.Rule.Expr {
			if expr.Counter != nil {
				return expr.Counter.Packets
			}
		}
	}
	panic("no drop counter")
}

type tunnel struct{ io.ReadWriteCloser }

func (tunnel) LocalAddr() net.Addr              { return nil }
func (tunnel) RemoteAddr() net.Addr             { return nil }
func (tunnel) SetDeadline(time.Time) error      { return nil }
func (tunnel) SetReadDeadline(time.Time) error  { return nil }
func (tunnel) SetWriteDeadline(time.Time) error { return nil }
func echo(ctx context.Context, c *transport.Client) error {
	s, e := c.DialTCP(ctx, "127.0.0.1:32554", []byte("new-echo"))
	if e != nil {
		return e
	}
	defer s.Close()
	data := make([]byte, 8)
	_, e = io.ReadFull(s, data)
	if e == nil && string(data) != "new-echo" {
		return fmt.Errorf("bad echo")
	}
	return e
}
func page(ctx context.Context, c *transport.Client, roots *x509.CertPool) error {
	s, e := c.DialTCP(ctx, "127.0.0.1:32443", nil)
	if e != nil {
		return e
	}
	defer s.Close()
	conn := tls.Client(tunnel{s}, &tls.Config{ServerName: "nexus.test", RootCAs: roots, MinVersion: tls.VersionTLS13})
	if e = conn.HandshakeContext(ctx); e != nil {
		return e
	}
	reader := bufio.NewReader(conn)
	// HTTP/1.1 keep-alive. Receive and verify the HTML, then both referenced assets.
	for _, path := range []string{"/", "/style.css", "/pixel.svg"} {
		req, _ := http.NewRequest("GET", "https://nexus.test"+path, nil)
		if e = req.Write(conn); e != nil {
			return e
		}
		resp, e := http.ReadResponse(reader, req)
		if e != nil {
			return e
		}
		data, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
		resp.Body.Close()
		if e != nil || resp.StatusCode != 200 {
			return fmt.Errorf("incomplete page")
		}
		valid := map[string]string{"/": `<link rel="stylesheet" href="/style.css"><img src="/pixel.svg">`, "/style.css": "img{width:16px}", "/pixel.svg": `<svg xmlns="http://www.w3.org/2000/svg"><circle r="8"/></svg>`}
		if string(data) != valid[path] {
			return fmt.Errorf("invalid page bytes")
		}
	}
	return nil
}
func main() {
	dir := os.Args[1]
	hold := time.Duration(must(strconv.Atoi(os.Args[2]))) * time.Second
	phase := time.Duration(must(strconv.Atoi(os.Args[3]))) * time.Millisecond
	key := must(x509.ParsePKCS8PrivateKey(must(os.ReadFile("device.key.der")))).(*ecdsa.PrivateKey)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(must(os.ReadFile("ca.pem")))
	cfg := transport.Config{Authority: "nexus.test:31443", Endpoint: "192.0.2.2:31443", Mode: "auto", Roots: roots, Protect: func(int) bool { return true }, Sign: func(m []byte) ([]byte, error) {
		h := sha256.Sum256(m)
		r, s, e := ecdsa.Sign(rand.Reader, key, h[:])
		if e != nil {
			return nil, e
		}
		return append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...), nil
	}}

	transport.DrainTransportTrace()
	defer func() { fmt.Println(transport.DrainTransportTrace()) }()
	filter(dir)
	event("cold_start")
	cold := must(transport.Start(context.Background(), cfg))
	if cold.State() != "h2" {
		panic("cold lane")
	}
	if e := cold.Confirm(); e != nil {
		panic(e)
	}
	if e := echo(context.Background(), cold); e != nil {
		panic(e)
	}
	event("cold_echo")
	cold.Stop()
	if os.Getenv("M5_COLD_ONLY") == "1" {
		return
	}
	filter("clear")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	c := must(transport.Start(ctx, cfg))
	defer c.Stop()
	if c.State() != "h3" {
		panic("warm lane")
	}
	if e := c.Confirm(); e != nil {
		panic(e)
	}
	// An established, paced bidirectional business flow keeps supplying samples.
	first := make(chan struct{})
	go func() {
		seen := false
		payload := bytes.Repeat([]byte{'x'}, 4096)
		got := make([]byte, len(payload))
		for ctx.Err() == nil {
			stream, e := c.DialTCP(ctx, "127.0.0.1:32554", nil)
			if e != nil {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			for {
				if _, e = stream.Write(payload); e != nil {
					break
				}
				if _, e = io.ReadFull(stream, got); e != nil || !bytes.Equal(payload, got) {
					break
				}
				if !seen {
					seen = true
					close(first)
				}
				time.Sleep(15 * time.Millisecond)
			}
			stream.Close()
		}
	}()
	select {
	case <-first:
	case <-ctx.Done():
		panic("warmup failed")
	}
	time.Sleep(550*time.Millisecond + phase)
	filter(dir)
	event("block")
	wait := func(lane string, d time.Duration) {
		end := time.Now().Add(d)
		for c.State() != lane && time.Now().Before(end) {
			time.Sleep(5 * time.Millisecond)
		}
		if c.State() != lane {
			panic("lane timeout: " + lane)
		}
	}
	early := os.Getenv("M5_APPLICATION") == "1"
	if !early {
		wait("h2", 12*time.Second)
	}
	done := make(chan error, 2)
	request := func(name string, send func(context.Context) error) {
		requestCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		event(name + "_start")
		for {
			e := send(requestCtx)
			if e == nil {
				event(name)
				done <- nil
				return
			}
			if !early || requestCtx.Err() != nil {
				done <- e
				return
			}
			// Both synthetic requests are idempotent. Retry only a returned error.
			event(name + "_retry")
			time.Sleep(10 * time.Millisecond)
		}
	}
	go request("new_echo", func(ctx context.Context) error { return echo(ctx, c) })
	go request("page_complete", func(ctx context.Context) error { return page(ctx, c, roots) })
	for range 2 {
		if e := <-done; e != nil {
			panic(e)
		}
	}
	// Continue supplying genuine business work on the newly selected route even if
	// the pre-fault long-lived flow is allowed to drain on the previous route.
	go func() {
		for ctx.Err() == nil {
			if err := echo(ctx, c); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	if hold < 0 {
		attempts := 0
		deadline := time.Now().Add(45 * time.Second)
		marker := "\trecovery_fail\th3\t"
		if early {
			marker = "\trecovery_start\th3\t"
		}
		for attempts < 3 {
			events := transport.DrainTransportTrace()
			if events != "" {
				fmt.Println(events)
				attempts += strings.Count(events, marker)
			}
			if time.Now().After(deadline) {
				panic("backoff cap not reached")
			}
			time.Sleep(5 * time.Millisecond)
		}
		if early {
			// After the third dial begins, confirm a packet from this attempt
			// actually hit the receiving INPUT drop rule before releasing it.
			count := dropped(dir)
			for dropped(dir) == count {
				if time.Now().After(deadline) {
					panic("recovery datagram not dropped")
				}
				time.Sleep(5 * time.Millisecond)
			}
			event("recovery_packet_dropped")
			// Spread release phases uniformly over the capped 8-second interval.
			holdMillis := must(strconv.Atoi(os.Getenv("M5_RELEASE_MS")))
			time.Sleep(time.Duration(holdMillis) * time.Millisecond)
		}
	} else {
		time.Sleep(hold)
	}
	filter("clear")
	event("unblock")
	wait("h3", 50*time.Second)
	event("returned")
}
