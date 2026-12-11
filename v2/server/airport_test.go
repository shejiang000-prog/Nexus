package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/shejiang000-prog/Nexus/v2/proof"
)

type airportTester struct {
	t      *testing.T
	a      *Airport
	secret []byte
}

func writeUsers(t *testing.T, dir string, users map[int64][]byte) {
	t.Helper()
	type entry struct {
		ID     int64  `json:"id"`
		Digest string `json:"digest"`
	}
	var list []entry
	for id, token := range users {
		d := sha256.Sum256(token)
		list = append(list, entry{id, hex.EncodeToString(d[:])})
	}
	b, _ := json.Marshal(map[string]any{"users": list})
	if err := writeAtomic(filepath.Join(dir, airportUsersFile), b); err != nil {
		t.Fatal(err)
	}
	// Coarse file systems can keep the same modification time.
	future := time.Now().Add(time.Duration(len(b)) * time.Millisecond)
	os.Chtimes(filepath.Join(dir, airportUsersFile), future, future)
}

func (x airportTester) enroll(token []byte, key *ecdsa.PrivateKey, request proof.ID) (proof.ID, error) {
	pub := elliptic.MarshalCompressed(elliptic.P256(), key.X, key.Y)
	msg, err := proof.RedeemMessage(x.secret, request, sha256.Sum256(token), pub)
	if err != nil {
		x.t.Fatal(err)
	}
	h := sha256.Sum256(msg)
	r, s, err := ecdsa.Sign(rand.Reader, key, h[:])
	if err != nil {
		x.t.Fatal(err)
	}
	sig := append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	id, _, err := x.a.redeem(context.Background(), x.secret, token, pub, sig, request, "")
	return id, err
}

func TestAirportEnrollRevokeAndMeter(t *testing.T) {
	dir := t.TempDir()
	tokA, tokB := make([]byte, 32), make([]byte, 32)
	rand.Read(tokA)
	rand.Read(tokB)
	writeUsers(t, dir, map[int64][]byte{7: tokA})
	a, err := OpenAirport(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	x := airportTester{t, a, make([]byte, 32)}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var req proof.ID
	rand.Read(req[:])

	if _, err := x.enroll(tokB, key, req); err == nil {
		t.Fatal("unknown token enrolled")
	}
	id, err := x.enroll(tokA, key, req)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := x.enroll(tokA, key, req); err != nil || again != id {
		t.Fatal("retry with the same request must return the same device", err)
	}
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if _, err := x.enroll(tokA, other, req); err == nil {
		t.Fatal("same request with another key must fail")
	}
	if a.Lookup(id) == nil {
		t.Fatal("enrolled device not found")
	}

	// Bytes count toward the user in both directions.
	c1, c2 := net.Pipe()
	m := a.meter(id, c1)
	go func() { buf := make([]byte, 100); c2.Read(buf); c2.Write(make([]byte, 300)) }()
	m.Write(make([]byte, 100))
	buf := make([]byte, 300)
	n := 0
	for n < 300 {
		k, err := m.Read(buf[n:])
		if err != nil {
			t.Fatal(err)
		}
		n += k
	}
	if err := a.writeUsage(); err != nil {
		t.Fatal(err)
	}
	var usage struct {
		Boot  string
		Users map[string][2]uint64
	}
	b, _ := os.ReadFile(filepath.Join(dir, airportUsageFile))
	json.Unmarshal(b, &usage)
	if usage.Boot == "" || usage.Users["7"] != [2]uint64{100, 300} {
		t.Fatalf("usage = %s", b)
	}

	// Removing the user stops active flows and refuses the device.
	stopped := make(chan struct{})
	var once sync.Once
	unregister, _, ok := a.register(id, func() { once.Do(func() { close(stopped) }) })
	if !ok {
		t.Fatal("register failed")
	}
	defer unregister()
	writeUsers(t, dir, map[int64][]byte{8: tokB})
	if err := a.reloadUsers(false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("removed user's flow kept running")
	}
	if a.Lookup(id) != nil {
		t.Fatal("removed user's device still accepted")
	}
	if _, _, ok := a.register(id, func() {}); ok {
		t.Fatal("removed user's device registered a flow")
	}

	// Devices survive a restart and come back with their user.
	a.Close()
	writeUsers(t, dir, map[int64][]byte{7: tokA})
	a2, err := OpenAirport(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Close()
	if a2.Lookup(id) == nil {
		t.Fatal("device lost after restart")
	}
}

func TestAirportBadUsersFileKeepsUsers(t *testing.T) {
	dir := t.TempDir()
	tok := make([]byte, 32)
	rand.Read(tok)
	writeUsers(t, dir, map[int64][]byte{1: tok})
	a, err := OpenAirport(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	os.WriteFile(filepath.Join(dir, airportUsersFile), []byte("{broken"), 0600)
	future := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(dir, airportUsersFile), future, future)
	if err := a.reloadUsers(false); err == nil {
		t.Fatal("broken file accepted")
	}
	if len(a.users) != 1 {
		t.Fatal("broken file dropped users")
	}
}

func TestAirportForgetsGoneDevices(t *testing.T) {
	dir := t.TempDir()
	tok := make([]byte, 32)
	rand.Read(tok)
	writeUsers(t, dir, map[int64][]byte{1: tok})
	a, err := OpenAirport(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var req proof.ID
	rand.Read(req[:])
	x := airportTester{t, a, make([]byte, 32)}
	if _, err := x.enroll(tok, key, req); err != nil {
		t.Fatal(err)
	}
	writeUsers(t, dir, map[int64][]byte{})
	a.reloadUsers(false)
	a.prune(time.Now().Add(airportForget - time.Hour))
	if len(a.devices) != 1 {
		t.Fatal("forgot a device too early")
	}
	a.prune(time.Now().Add(airportForget + time.Hour))
	if len(a.devices) != 0 {
		t.Fatal("kept a device past the limit")
	}
}
