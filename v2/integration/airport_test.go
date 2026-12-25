package integration

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/shejiang000-prog/Nexus/v2/enrollment"
	"github.com/shejiang000-prog/Nexus/v2/mobile"
	"github.com/shejiang000-prog/Nexus/v2/transport"
)

// An airport node takes its accounts from users.json, enrolls devices with the
// ordinary invitation, counts their bytes and drops them when the user goes.
func TestAirportNode(t *testing.T) {
	bin := os.Getenv("NEXUS_NODE_TEST_BINARY")
	if bin == "" {
		t.Skip("set NEXUS_NODE_TEST_BINARY to a built nexus-node")
	}
	dir := t.TempDir()
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	// Sends a byte a second, and hangs up when the other side stops sending.
	ticks, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ticks.Close()
	go func() {
		for {
			c, err := ticks.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(io.Discard, c); c.Close() }()
			go func() {
				for {
					if _, err := c.Write([]byte("x")); err != nil {
						return
					}
					time.Sleep(time.Second)
				}
			}()
		}
	}()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	probe.Close()

	token := make([]byte, 32)
	rand.Read(token)
	setUsers := func(present bool) {
		var users []map[string]any
		if present {
			d := sha256.Sum256(token)
			users = append(users, map[string]any{"id": 42, "digest": hex.EncodeToString(d[:])})
		}
		b, _ := json.Marshal(map[string]any{"users": users})
		tmp := filepath.Join(dir, ".users")
		if err := os.WriteFile(tmp, b, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, "users.json")); err != nil {
			t.Fatal(err)
		}
	}
	setUsers(true)

	var log bytes.Buffer
	cmd := exec.Command(bin, "airport", "-dir", dir, "-ip", "127.0.0.1", "-port", strconv.Itoa(port), "-allow-exact", echo.Addr().String()+","+ticks.Addr().String())
	cmd.Env = []string{"HOME=" + dir, "GORACE=atexit_sleep_ms=0"}
	cmd.Stderr = &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Signal(os.Interrupt)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil || bytes.Contains(log.Bytes(), []byte("DATA RACE")) {
				t.Errorf("node exit %v\n%s", err, log.String())
			}
		case <-time.After(8 * time.Second):
			cmd.Process.Kill()
			t.Error("node shutdown timeout")
		}
	}()
	endpoint := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	var pin []byte
	for deadline := time.Now().Add(10 * time.Second); ; {
		if c, err := net.DialTimeout("tcp", endpoint, 100*time.Millisecond); err == nil {
			c.Close()
			if b, err := os.ReadFile(filepath.Join(dir, "ip-cert.pem")); err == nil {
				block, _ := pem.Decode(b)
				cert, err := x509.ParseCertificate(block.Bytes)
				if err != nil {
					t.Fatal(err)
				}
				d := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
				pin = d[:]
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("node not ready: %s", log.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	// This is the link a panel puts in a Nexus subscription.
	enc := base64.RawURLEncoding.EncodeToString
	body, _ := json.Marshal(map[string]any{"v": 2, "host": "127.0.0.1", "port": port, "invite": enc(token), "pin": enc(pin), "name": "香港 1"})
	invite, err := enrollment.Parse("nexus://invite/v2#" + enc(body))
	if err != nil {
		t.Fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	request := make([]byte, 16)
	rand.Read(request)
	pub := elliptic.MarshalCompressed(key.Curve, key.X, key.Y)
	receipt, err := enrollment.Redeem(invite, "", nil, request, pub, deviceSigner{key})
	if err != nil {
		t.Fatal(err)
	}
	again, err := enrollment.Redeem(invite, "", nil, request, pub, deviceSigner{key})
	if err != nil || again.DeviceID != receipt.DeviceID {
		t.Fatal("repeated enrollment must return the same device", err)
	}
	id, _ := hex.DecodeString(receipt.DeviceID)

	// Flows stay open through more than a minute without data, in both directions or
	// only from the client.
	const quiet = 66 * time.Second
	quietDone := make(chan error, 4)
	for _, mode := range []string{"h2", "h3"} {
		c, err := mobile.StartPinned(invite.Authority(), endpoint, mode, nil, id, nil, deviceSigner{key}, nil, nil, nil, pin)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		defer c.Stop()
		go func() {
			s, err := c.DialTCP(echo.Addr().String(), nil)
			if err == nil {
				defer s.Close()
				time.Sleep(quiet)
				got := make([]byte, 5)
				if _, err = s.Write([]byte("hello")); err == nil {
					_, err = io.ReadFull(streamReader{s}, got)
				}
			}
			if err != nil {
				err = fmt.Errorf("%s flow silent both ways: %w", mode, err)
			}
			quietDone <- err
		}()
		go func() {
			s, err := c.DialTCP(ticks.Addr().String(), nil)
			if err == nil {
				defer s.Close()
				for start := time.Now(); err == nil && time.Since(start) < quiet; {
					_, err = s.Read(16)
				}
			}
			if err != nil {
				err = fmt.Errorf("%s flow with a silent client: %w", mode, err)
			}
			quietDone <- err
		}()
	}

	const size = 256 << 10
	var sent int
	for _, mode := range []string{"h2", "h3"} {
		c, err := mobile.StartPinned(invite.Authority(), endpoint, mode, nil, id, nil, deviceSigner{key}, nil, nil, nil, pin)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		s, err := c.DialTCP(echo.Addr().String(), nil)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		payload := make([]byte, size)
		rand.Read(payload)
		go s.Write(payload)
		got := make([]byte, size)
		if _, err := io.ReadFull(streamReader{s}, got); err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("%s echo: %v", mode, err)
		}
		sent += size
		s.Close()
		c.Stop()
	}

	// Usage reaches the file within a few seconds, counted once per direction.
	var usage struct {
		Boot  string               `json:"boot"`
		Users map[string][2]uint64 `json:"users"`
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		b, _ := os.ReadFile(filepath.Join(dir, "usage.json"))
		json.Unmarshal(b, &usage)
		if u := usage.Users["42"]; u[0] >= uint64(sent) && u[1] >= uint64(sent) {
			if u[0] > uint64(sent)+1024 || u[1] > uint64(sent)+1024 {
				t.Fatalf("usage over-counted: %v for %d", u, sent)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("usage not recorded: %+v", usage)
		}
		time.Sleep(200 * time.Millisecond)
	}

	for range 4 {
		if err := <-quietDone; err != nil {
			t.Error(err)
		}
	}

	// Removing the user cuts an open flow within two seconds.
	c, err := mobile.StartPinned(invite.Authority(), endpoint, "h3", nil, id, nil, deviceSigner{key}, nil, nil, nil, pin)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Stop()
	s, err := c.DialTCP(echo.Addr().String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	setUsers(false)
	start := time.Now()
	closed := make(chan struct{})
	go func() {
		for {
			if _, err := s.Read(1024); err != nil {
				close(closed)
				return
			}
		}
	}()
	select {
	case <-closed:
		t.Logf("flow closed %v after the user was removed", time.Since(start).Round(time.Millisecond))
	case <-time.After(3 * time.Second):
		t.Fatal("flow survived the user's removal")
	}
	if c2, err := mobile.StartPinned(invite.Authority(), endpoint, "h2", nil, id, nil, deviceSigner{key}, nil, nil, nil, pin); err == nil {
		defer c2.Stop()
		if s2, err := c2.DialTCP(echo.Addr().String(), nil); err == nil {
			s2.Close()
			t.Fatal("removed user's device opened a flow")
		} else if code := mobile.ErrorCode(err); code != int32(transport.Authentication) {
			t.Fatalf("removed user's device: code %d, %v", code, err)
		}
	}
}

type streamReader struct{ s *mobile.Stream }

func (r streamReader) Read(p []byte) (int, error) {
	b, err := r.s.Read(min(len(p), 16384))
	return copy(p, b), err
}
