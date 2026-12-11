package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/shejiang000-prog/Nexus/v2/proof"
)

// Airport mode lets a commercial panel own the accounts. The panel's agent
// writes users.json with the SHA-256 digest of each user's invite token. A
// device enrolls with the ordinary V2 invite proof against one of those
// digests, so the client side is the same as a shared node. The node keeps its
// devices in devices.json and writes per-user byte counters to usage.json.
//
// A device works only while its digest is in users.json: removing a user (or
// changing their token) disconnects their devices within one reload.
const (
	airportUsersFile   = "users.json"
	airportDevicesFile = "devices.json"
	airportUsageFile   = "usage.json"
	airportPoll        = time.Second
	airportUsageEvery  = 5 * time.Second
	airportForget      = 30 * 24 * time.Hour
	// A safety bound against a client that enrolls in a loop, not a plan limit.
	airportDevicesPerUser = 1024
)

type airportDevice struct {
	Request []byte `json:"request"`
	Key     []byte `json:"key"`
	Digest  []byte `json:"digest"`
	Created int64  `json:"created"`
	Gone    int64  `json:"gone,omitempty"` // When its digest left users.json.
	pub     *ecdsa.PublicKey
}

type airportUsage struct{ up, down atomic.Uint64 }

type Airport struct {
	dir       string
	boot      string
	mu        sync.Mutex
	users     map[[32]byte]int64
	devices   map[proof.ID]*airportDevice
	active    map[proof.ID]map[*activeFlow]struct{}
	usage     map[int64]*airportUsage
	closing   bool
	seen      os.FileInfo
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func OpenAirport(dir string) (*Airport, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("absolute airport directory required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	var boot [8]byte
	rand.Read(boot[:])
	a := &Airport{dir: dir, boot: hex.EncodeToString(boot[:]), users: map[[32]byte]int64{},
		devices: map[proof.ID]*airportDevice{}, active: map[proof.ID]map[*activeFlow]struct{}{},
		usage: map[int64]*airportUsage{}, stop: make(chan struct{}), done: make(chan struct{})}
	if err := a.loadDevices(); err != nil {
		return nil, err
	}
	if err := a.reloadUsers(true); err != nil {
		return nil, err
	}
	go a.loop()
	return a, nil
}

func (a *Airport) path(name string) string { return filepath.Join(a.dir, name) }

func (a *Airport) loadDevices() error {
	b, err := os.ReadFile(a.path(airportDevicesFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var saved map[string]*airportDevice
	if err = json.Unmarshal(b, &saved); err != nil {
		return errors.New("invalid airport device file")
	}
	for k, d := range saved {
		raw, err := hex.DecodeString(k)
		if err != nil || len(raw) != 16 || len(d.Request) != 16 || len(d.Digest) != 32 {
			return errors.New("invalid airport device file")
		}
		x, y := elliptic.UnmarshalCompressed(elliptic.P256(), d.Key)
		if x == nil {
			return errors.New("invalid airport device file")
		}
		d.pub = &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}
		a.devices[proof.ID(raw)] = d
	}
	return nil
}

// saveDevicesLocked must run with a.mu held.
func (a *Airport) saveDevicesLocked() error {
	out := make(map[string]*airportDevice, len(a.devices))
	for id, d := range a.devices {
		out[hex.EncodeToString(id[:])] = d
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return writeAtomic(a.path(airportDevicesFile), b)
}

func writeAtomic(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// reloadUsers rereads users.json when it changed. A missing file means no
// users. A malformed file keeps the previous users, so a half-written file from
// a careless writer never cuts every customer off.
func (a *Airport) reloadUsers(force bool) error {
	info, err := os.Stat(a.path(airportUsersFile))
	if errors.Is(err, os.ErrNotExist) {
		info = nil
	} else if err != nil {
		return err
	}
	a.mu.Lock()
	unchanged := !force && (info == nil) == (a.seen == nil) && (info == nil || info.ModTime().Equal(a.seen.ModTime()) && info.Size() == a.seen.Size())
	a.mu.Unlock()
	if unchanged {
		return nil
	}
	users := map[[32]byte]int64{}
	if info != nil {
		b, err := os.ReadFile(a.path(airportUsersFile))
		if err != nil {
			return err
		}
		var file struct {
			Users []struct {
				ID     int64  `json:"id"`
				Digest string `json:"digest"`
			} `json:"users"`
		}
		if err = json.Unmarshal(b, &file); err != nil {
			return errors.New("invalid airport users file")
		}
		for _, u := range file.Users {
			raw, err := hex.DecodeString(u.Digest)
			if err != nil || len(raw) != 32 || u.ID <= 0 {
				return errors.New("invalid airport users file")
			}
			users[[32]byte(raw)] = u.ID
		}
	}
	now := time.Now().Unix()
	var stops []func()
	a.mu.Lock()
	a.seen = info
	a.users = users
	changed := false
	for id, d := range a.devices {
		if _, ok := users[[32]byte(d.Digest)]; ok {
			if d.Gone != 0 {
				d.Gone, changed = 0, true
			}
			continue
		}
		if d.Gone == 0 {
			d.Gone, changed = now, true
		}
		for flow := range a.active[id] {
			stops = append(stops, flow.stop)
		}
	}
	if changed {
		a.saveDevicesLocked()
	}
	a.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
	return nil
}

func (a *Airport) loop() {
	defer close(a.done)
	poll := time.NewTicker(airportPoll)
	defer poll.Stop()
	lastUsage, lastPrune := time.Time{}, time.Time{}
	for {
		select {
		case <-a.stop:
			a.writeUsage()
			return
		case now := <-poll.C:
			a.reloadUsers(false)
			if now.Sub(lastUsage) >= airportUsageEvery {
				a.writeUsage()
				lastUsage = now
			}
			if now.Sub(lastPrune) >= time.Hour {
				a.prune(now)
				lastPrune = now
			}
		}
	}
}

func (a *Airport) prune(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	changed := false
	for id, d := range a.devices {
		if d.Gone != 0 && now.Sub(time.Unix(d.Gone, 0)) > airportForget {
			delete(a.devices, id)
			changed = true
		}
	}
	if changed {
		a.saveDevicesLocked()
	}
}

// usage.json holds byte counters since this process started. "boot" changes
// with every start, so a reader adds the whole value after a restart.
func (a *Airport) writeUsage() error {
	a.mu.Lock()
	users := make(map[string][2]uint64, len(a.usage))
	for id, u := range a.usage {
		users[strconv.FormatInt(id, 10)] = [2]uint64{u.up.Load(), u.down.Load()}
	}
	a.mu.Unlock()
	b, err := json.Marshal(struct {
		Boot  string               `json:"boot"`
		Users map[string][2]uint64 `json:"users"`
	}{a.boot, users})
	if err != nil {
		return err
	}
	return writeAtomic(a.path(airportUsageFile), b)
}

func (a *Airport) Close() error {
	a.closeOnce.Do(func() {
		a.disconnectAll()
		close(a.stop)
		<-a.done
	})
	return nil
}

func (a *Airport) disconnectAll() {
	a.mu.Lock()
	a.closing = true
	var stops []func()
	for _, flows := range a.active {
		for flow := range flows {
			stops = append(stops, flow.stop)
		}
	}
	a.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
}

func (a *Airport) Lookup(id proof.ID) *ecdsa.PublicKey {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.keyLocked(id)
}

func (a *Airport) keyLocked(id proof.ID) *ecdsa.PublicKey {
	d := a.devices[id]
	if a.closing || d == nil {
		return nil
	}
	if _, ok := a.users[[32]byte(d.Digest)]; !ok {
		return nil
	}
	return d.pub
}

func (a *Airport) register(id proof.ID, stop func()) (func(), int64, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.keyLocked(id) == nil {
		return nil, 0, false
	}
	flow := &activeFlow{stop: stop}
	if a.active[id] == nil {
		a.active[id] = map[*activeFlow]struct{}{}
	}
	a.active[id][flow] = struct{}{}
	return func() {
		a.mu.Lock()
		delete(a.active[id], flow)
		if len(a.active[id]) == 0 {
			delete(a.active, id)
		}
		a.mu.Unlock()
	}, 0, true
}

func (a *Airport) redeem(_ context.Context, secret, token, public, sig []byte, request proof.ID, _ string) (id proof.ID, expires sql.NullInt64, err error) {
	if len(token) != 32 || len(sig) != 64 {
		return id, expires, errDenied
	}
	digest := sha256.Sum256(token)
	msg, err := proof.RedeemMessage(secret, request, digest, public)
	if err != nil {
		return id, expires, errDenied
	}
	x, y := elliptic.UnmarshalCompressed(elliptic.P256(), public)
	if x == nil {
		return id, expires, errDenied
	}
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}
	hash := sha256.Sum256(msg)
	if !ecdsa.Verify(pub, hash[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return id, expires, errDenied
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	user, ok := a.users[digest]
	if !ok || a.closing {
		return id, expires, errDenied
	}
	count := 0
	for known, d := range a.devices {
		if bytes.Equal(d.Request, request[:]) {
			// A lost reply retries with the same request ID and key.
			if !bytes.Equal(d.Key, public) || !bytes.Equal(d.Digest, digest[:]) {
				return id, expires, errDenied
			}
			return known, expires, nil
		}
		if a.users[[32]byte(d.Digest)] == user {
			count++
		}
	}
	if count >= airportDevicesPerUser {
		return id, expires, errDenied
	}
	rand.Read(id[:])
	a.devices[id] = &airportDevice{Request: append([]byte(nil), request[:]...), Key: append([]byte(nil), public...),
		Digest: digest[:], Created: time.Now().Unix(), pub: pub}
	if err = a.saveDevicesLocked(); err != nil {
		delete(a.devices, id)
		return proof.ID{}, expires, err
	}
	return id, expires, nil
}

// meter counts a flow's payload bytes toward the device's user.
func (a *Airport) meter(id proof.ID, c net.Conn) net.Conn {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := a.devices[id]
	if d == nil {
		return c
	}
	user, ok := a.users[[32]byte(d.Digest)]
	if !ok {
		return c
	}
	u := a.usage[user]
	if u == nil {
		u = new(airportUsage)
		a.usage[user] = u
	}
	return &meteredConn{Conn: c, u: u}
}

type meteredConn struct {
	net.Conn
	u *airportUsage
}

func (c *meteredConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.u.down.Add(uint64(n))
	return n, err
}

func (c *meteredConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.u.up.Add(uint64(n))
	return n, err
}

func (c *meteredConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

var nodeAirports = caddy.NewUsagePool()

type nodeAirport struct{ *Airport }

func (a nodeAirport) Destruct() error { return a.Close() }

// Caddy reloads keep one Airport per directory, so counters and active flows
// survive a configuration change.
func acquireAirport(dir string) (*Airport, func() error, error) {
	if !filepath.IsAbs(dir) {
		return nil, nil, errors.New("absolute airport directory required")
	}
	dir = filepath.Clean(dir)
	value, _, err := nodeAirports.LoadOrNew(dir, func() (caddy.Destructor, error) {
		a, err := OpenAirport(dir)
		if err != nil {
			return nil, err
		}
		return nodeAirport{a}, nil
	})
	if err != nil {
		return nil, nil, err
	}
	release := sync.OnceValue(func() error { _, err := nodeAirports.Delete(dir); return err })
	return value.(nodeAirport).Airport, release, nil
}
