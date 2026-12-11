package integration

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shejiang000-prog/Nexus/v2/padding"
	"github.com/shejiang000-prog/Nexus/v2/proof"
	"github.com/shejiang000-prog/Nexus/v2/transport"
	"golang.org/x/net/http2"
)

func TestPaddingEndToEndAndCompat(t *testing.T) {
	bin := os.Getenv("NEXUS_NODE_TEST_BINARY")
	if bin == "" {
		t.Skip("set NEXUS_NODE_TEST_BINARY to a built nexus-node")
	}

	startNode := func(t *testing.T, disableServerPad bool) (authority, endpoint, echoAddr string, roots *x509.CertPool, id proof.ID, sign proof.Sign) {
		t.Helper()
		dir := t.TempDir()
		site := t.TempDir()
		skey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{
			SerialNumber: big.NewInt(1),
			Subject:      pkix.Name{CommonName: "Nexus padding test"},
			DNSNames:     []string{"nexus.test"},
			IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
			NotBefore:    time.Now().Add(-time.Minute),
			NotAfter:     time.Now().Add(time.Hour),
			IsCA:         true, BasicConstraintsValid: true,
			KeyUsage:    x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, cert, cert, &skey.PublicKey, skey)
		if err != nil {
			t.Fatal(err)
		}
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		pk, err := x509.MarshalPKCS8PrivateKey(skey)
		if err != nil {
			t.Fatal(err)
		}
		crtPath := filepath.Join(dir, "server.pem")
		keyPath := filepath.Join(dir, "server.key")
		if err := os.WriteFile(crtPath, ca, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk}), 0600); err != nil {
			t.Fatal(err)
		}

		// Pick an ephemeral port.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		endpoint = ln.Addr().String()
		ln.Close()
		_, port, _ := net.SplitHostPort(endpoint)
		authority = net.JoinHostPort("nexus.test", port)

		// Echo target server.
		echoLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { echoLn.Close() })
		echoAddr = echoLn.Addr().String()
		go func() {
			for {
				c, err := echoLn.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					_, _ = io.Copy(c, c)
				}(c)
			}
		}()

		dkey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		id = proof.ID{7, 8, 9}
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
			"allow_exact":     []string{echoAddr},
			"disable_padding": disableServerPad,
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
		cfgBytes, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(dir, "node.json")
		if err := os.WriteFile(cfgPath, cfgBytes, 0600); err != nil {
			t.Fatal(err)
		}

		lab := &nodeLab{bin: bin, dir: dir, config: cfgPath, endpoint: endpoint}
		lab.start(t)
		t.Cleanup(func() { lab.stop(t, os.Kill) })

		roots = x509.NewCertPool()
		roots.AppendCertsFromPEM(ca)
		return authority, endpoint, echoAddr, roots, id, sign
	}

	combos := []struct {
		name      string
		serverOff bool
		clientOff bool
	}{
		{"new_client_new_server", false, false},
		{"old_client_new_server", false, true},
		{"new_client_old_server", true, false},
	}

	for _, combo := range combos {
		t.Run(combo.name, func(t *testing.T) {
			authority, endpoint, echoAddr, roots, id, sign := startNode(t, combo.serverOff)
			for _, mode := range []string{"h2", "h3"} {
				t.Run(mode, func(t *testing.T) {
					c, err := transport.Start(t.Context(), transport.Config{
						Authority:      authority,
						Endpoint:       endpoint,
						Mode:           mode,
						Device:         id,
						Roots:          roots,
						Sign:           sign,
						DisablePadding: combo.clientOff,
					})
					if err != nil {
						t.Fatal(err)
					}
					defer c.Stop()
					if err := c.Confirm(); err != nil {
						t.Fatalf("Confirm: %v", err)
					}

					// Stream 1: optimistic initial + multiple writes spanning padded->passthrough transition.
					s, err := c.DialTCP(t.Context(), echoAddr, bytes.Repeat([]byte("I"), 1500))
					if err != nil {
						t.Fatalf("DialTCP: %v", err)
					}
					var sent bytes.Buffer
					sent.Write(bytes.Repeat([]byte("I"), 1500))
					chunks := [][]byte{
						bytes.Repeat([]byte("a"), 64),
						bytes.Repeat([]byte("b"), 2100),
						bytes.Repeat([]byte("c"), 128),
						bytes.Repeat([]byte("d"), 65536),
						bytes.Repeat([]byte("e"), 131072),
					}
					errCh := make(chan error, 1)
					go func() {
						for _, ch := range chunks {
							if _, err := s.Write(ch); err != nil {
								errCh <- err
								return
							}
						}
						errCh <- s.(interface{ CloseWrite() error }).CloseWrite()
					}()
					for _, ch := range chunks {
						sent.Write(ch)
					}
					got, err := io.ReadAll(s)
					s.Close()
					if werr := <-errCh; werr != nil {
						t.Fatalf("Write/CloseWrite: %v", werr)
					}
					if err != nil {
						t.Fatalf("ReadAll: %v", err)
					}
					if !bytes.Equal(got, sent.Bytes()) {
						t.Fatalf("echo mismatch: got %d bytes, want %d bytes", len(got), sent.Len())
					}
				})
			}
		})
	}

	t.Run("server_closes_stream_on_malformed_uplink_padding", func(t *testing.T) {
		authority, endpoint, echoAddr, roots, id, sign := startNode(t, false)
		conn, err := tls.Dial("tcp", endpoint, &tls.Config{
			ServerName: "nexus.test",
			RootCAs:    roots,
			NextProtos: []string{"h2"},
			MinVersion: tls.VersionTLS13,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		state := conn.ConnectionState()
		secret, err := proof.Secret(authority, state.ExportKeyingMaterial)
		if err != nil {
			t.Fatal(err)
		}
		authHeader, err := proof.Create(secret, id, sign)
		if err != nil {
			t.Fatal(err)
		}
		tr := &http2.Transport{}
		cc, err := tr.NewClientConn(conn)
		if err != nil {
			t.Fatal(err)
		}
		pr, pw := io.Pipe()
		req := &http.Request{
			Method:        "CONNECT",
			Host:          echoAddr,
			URL:           &url.URL{Scheme: "https", Host: echoAddr},
			Header:        http.Header{"Proxy-Authorization": {authHeader}, padding.Header: {padding.ReqBoth}},
			Body:          pr,
			ContentLength: -1,
		}
		go func() {
			// Invalid frame: dataLen = 0, padLen = 100.
			_, _ = pw.Write([]byte{0x00, 0x00, 0x00, 0x64})
		}()
		resp, err := cc.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get(padding.Header) != padding.RespDown {
			t.Fatalf("unexpected response: status=%d pad=%q", resp.StatusCode, resp.Header.Get(padding.Header))
		}
		done := make(chan error, 1)
		go func() {
			_, err := io.ReadAll(resp.Body)
			done <- err
		}()
		select {
		case <-done:
			// Server closed/reset the stream cleanly without hanging.
		case <-time.After(3 * time.Second):
			t.Fatal("server did not close stream after malformed uplink padding frame")
		}
	})
}
