package transport

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/shejiang000-prog/Nexus/v2/padding"
)

func TestPaddingNegotiationAndCompat(t *testing.T) {
	t.Run("confirm enables uplink padding on first TCP stream including initial", func(t *testing.T) {
		var mu sync.Mutex
		var seenHeaders []string
		var rawBody []byte

		lane := &transportLane{
			authority: "nexus.test:443",
			health:    "https://nexus.test:443/health.bin",
			kind:      "h2",
			usable:    func() bool { return true },
			round: func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodHead {
					return &http.Response{
						StatusCode: 200,
						Header: http.Header{
							"Proxy-Authentication-Info": {"Nexus2"},
							padding.Header:              {padding.RespCap},
						},
						Body: http.NoBody,
					}, nil
				}
				mu.Lock()
				seenHeaders = append(seenHeaders, r.Header.Get(padding.Header))
				mu.Unlock()
				// Server reads padded uplink and writes padded downlink.
				pr, pw := io.Pipe()
				go func() {
					defer pw.Close()
					// Capture raw wire bytes from request body so we verify it is framed.
					var wire bytes.Buffer
					up := io.TeeReader(r.Body, &wire)
					decoded, err := io.ReadAll(padding.NewReader(up))
					mu.Lock()
					rawBody = append([]byte(nil), wire.Bytes()...)
					mu.Unlock()
					if err != nil {
						return
					}
					w := padding.NewWriter(pw)
					_, _ = w.Write(decoded)
				}()
				return &http.Response{
					StatusCode: 200,
					Header: http.Header{
						"Proxy-Authentication-Info": {"Nexus2"},
						padding.Header:              {padding.RespDown},
					},
					Body: pr,
				}, nil
			},
		}
		c := Client{s: &selector{ctx: t.Context(), lane: lane}}
		if err := c.Confirm(); err != nil {
			t.Fatalf("Confirm: %v", err)
		}
		if !lane.peerPad.Load() {
			t.Fatal("Confirm did not record server padding capability")
		}
		stream, err := c.DialTCP(t.Context(), "destination.test:443", []byte("optimistic-hello"))
		if err != nil {
			t.Fatalf("DialTCP: %v", err)
		}
		if _, err := stream.Write([]byte("-second")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := stream.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
			t.Fatalf("CloseWrite: %v", err)
		}
		got, err := io.ReadAll(stream)
		stream.Close()
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		if string(got) != "optimistic-hello-second" {
			t.Fatalf("got %q, want %q", got, "optimistic-hello-second")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(seenHeaders) != 1 || seenHeaders[0] != padding.ReqBoth {
			t.Fatalf("expected %q header on first stream after Confirm, got %v", padding.ReqBoth, seenHeaders)
		}
		if len(rawBody) <= len("optimistic-hello-second") {
			t.Fatalf("expected padded uplink wire bytes > payload, got %d", len(rawBody))
		}
	})

	t.Run("cold stream 1 uses r1 then stream 2 upgrades to rw1", func(t *testing.T) {
		var seenHeaders []string
		lane := &transportLane{
			authority: "nexus.test:443",
			kind:      "h2",
			usable:    func() bool { return true },
			round: func(r *http.Request) (*http.Response, error) {
				hdr := r.Header.Get(padding.Header)
				seenHeaders = append(seenHeaders, hdr)
				pr, pw := io.Pipe()
				go func() {
					defer pw.Close()
					var up io.Reader = r.Body
					if hdr == padding.ReqBoth {
						up = padding.NewReader(r.Body)
					}
					data, err := io.ReadAll(up)
					if err != nil {
						return
					}
					w := padding.NewWriter(pw)
					_, _ = w.Write(data)
				}()
				return &http.Response{
					StatusCode: 200,
					Header: http.Header{
						"Proxy-Authentication-Info": {"Nexus2"},
						padding.Header:              {padding.RespDown},
					},
					Body: pr,
				}, nil
			},
		}
		c := Client{s: &selector{ctx: t.Context(), lane: lane}}
		for i, wantHdr := range []string{padding.ReqDown, padding.ReqBoth} {
			s, err := c.DialTCP(t.Context(), "destination.test:443", []byte("ping"))
			if err != nil {
				t.Fatalf("stream %d DialTCP: %v", i, err)
			}
			_ = s.(interface{ CloseWrite() error }).CloseWrite()
			got, err := io.ReadAll(s)
			s.Close()
			if err != nil || string(got) != "ping" {
				t.Fatalf("stream %d echo: got %q, err %v", i, got, err)
			}
			if seenHeaders[i] != wantHdr {
				t.Fatalf("stream %d header: got %q, want %q", i, seenHeaders[i], wantHdr)
			}
		}
	})

	t.Run("new client with legacy server works without padding", func(t *testing.T) {
		lane := &transportLane{
			authority: "nexus.test:443",
			kind:      "h2",
			usable:    func() bool { return true },
			round: func(r *http.Request) (*http.Response, error) {
				if r.Header.Get(padding.Header) != padding.ReqDown {
					t.Errorf("expected %q to legacy server, got %q", padding.ReqDown, r.Header.Get(padding.Header))
				}
				pr, pw := io.Pipe()
				go func() {
					defer pw.Close()
					_, _ = io.Copy(pw, r.Body)
				}()
				// Legacy server does not return Nexus-Pad.
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Proxy-Authentication-Info": {"Nexus2"}},
					Body:       pr,
				}, nil
			},
		}
		c := Client{s: &selector{ctx: t.Context(), lane: lane}}
		for range 2 {
			s, err := c.DialTCP(t.Context(), "destination.test:443", []byte("legacy-initial"))
			if err != nil {
				t.Fatalf("DialTCP: %v", err)
			}
			_ = s.(interface{ CloseWrite() error }).CloseWrite()
			got, err := io.ReadAll(s)
			s.Close()
			if err != nil || string(got) != "legacy-initial" {
				t.Fatalf("got %q, err %v", got, err)
			}
		}
	})

	t.Run("malformed downlink frame closes stream", func(t *testing.T) {
		lane := &transportLane{
			authority: "nexus.test:443",
			kind:      "h2",
			usable:    func() bool { return true },
			round: func(r *http.Request) (*http.Response, error) {
				// Return invalid frame header (dataLen=0, padLen=10).
				return &http.Response{
					StatusCode: 200,
					Header: http.Header{
						"Proxy-Authentication-Info": {"Nexus2"},
						padding.Header:              {padding.RespDown},
					},
					Body: io.NopCloser(strings.NewReader("\x00\x00\x00\x0a1234567890")),
				}, nil
			},
		}
		c := Client{s: &selector{ctx: t.Context(), lane: lane}}
		s, err := c.DialTCP(t.Context(), "destination.test:443", nil)
		if err != nil {
			t.Fatalf("DialTCP: %v", err)
		}
		buf := make([]byte, 32)
		if _, err := s.Read(buf); err == nil {
			t.Fatal("expected protocol error on malformed downlink frame")
		}
		if lane.active.Load() != 0 {
			t.Fatalf("stream was not closed after protocol error: active=%d", lane.active.Load())
		}
	})
}
