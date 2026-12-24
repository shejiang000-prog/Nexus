package main

import (
	"sync"
	"time"

	mobile "github.com/xtls/libxray/nexusmobile"
	"github.com/xtls/libxray/v2vpn"
	"github.com/xtls/xray-core/core"
)

// A v2Line is a V2 connection of its own for programs and sites assigned to a V2 node.
type v2Line struct {
	invite string
	line   *v2vpn.Line

	mu     sync.Mutex
	client *mobile.Client
}

// Opening a device takes an exclusive lock on the profile, so the lines take turns.
var lineDevices sync.Mutex

func (a *appRoutes) install(instance *core.Instance) error {
	if a == nil {
		return nil
	}
	for _, l := range a.lines {
		if err := l.line.Install(instance); err != nil {
			return err
		}
	}
	return nil
}

// connect opens the lines once the main connection is up. One that can't be reached is
// retried and never holds up the main connection, nor does its traffic take another node.
func (a *appRoutes) connect() {
	if a == nil {
		return
	}
	for _, l := range a.lines {
		go l.run()
	}
}

func (a *appRoutes) refreshNetwork() {
	if a == nil {
		return
	}
	for _, l := range a.lines {
		l.mu.Lock()
		if l.client != nil {
			l.client.RefreshNetwork()
		}
		l.mu.Unlock()
	}
}

func (l *v2Line) open() (*mobile.Client, error) {
	lineDevices.Lock()
	d, err := loadDeviceFor(l.invite, true)
	lineDevices.Unlock()
	if err != nil {
		return nil, err
	}
	client, err := mobile.StartPinned(d.Authority, d.Endpoint, "auto", d.CA, d.ID, d.Hello, d.Signer, nil, nil, nil, d.Pin)
	if err != nil {
		d.Signer.Close()
	}
	return client, err
}

// run keeps the line up for the life of the process, which is one session. A client
// reconnects by itself; it only stops for good when the node's certificate changed.
func (l *v2Line) run() {
	retry := 2 * time.Second
	for {
		client, err := l.open()
		if err != nil {
			time.Sleep(retry)
			retry = min(2*retry, time.Minute)
			continue
		}
		retry = 2 * time.Second
		l.use(client)
		for client.State() != "stopped" {
			time.Sleep(time.Second)
		}
		l.use(nil)
		client.Stop()
		time.Sleep(retry)
	}
}

func (l *v2Line) use(client *mobile.Client) {
	l.mu.Lock()
	l.client = client
	l.mu.Unlock()
	l.line.Use(client)
}
