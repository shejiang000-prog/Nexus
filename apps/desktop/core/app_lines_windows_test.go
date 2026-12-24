package main

import (
	"context"
	"testing"
	"time"

	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/outbound"
	"github.com/xtls/xray-core/transport"
	"github.com/xtls/xray-core/transport/pipe"
)

// A V2 node chosen for a program becomes an outbound of its own, added after the main one.
func TestTunAppV2Line(t *testing.T) {
	rules := []appRule{
		{Domains: []string{"site.invalid"}, SubscriptionID: testSub, NodeID: testNode},
		{Apps: []string{"claude.exe"}, SubscriptionID: testSub, NodeID: testNode},
	}
	routes, code := buildAppRoutes(rules, testSub, otherNode, func(sub, node, tag string) (*core.OutboundHandlerConfig, string, string) {
		return nil, "invitation", ""
	})
	if code != "" || routes == nil || len(routes.lines) != 1 || len(routes.outbounds) != 0 || len(routes.rules) != 2 || routes.apps["claude"] != "app-a" {
		t.Fatalf("routes %+v, code %q", routes, code)
	}
	appRouting = routes
	defer func() { appRouting = nil }()
	cfg, err := proxyConfig(21808, 21809, "global")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Inbound = nil
	instance, err := core.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	var packets *packetSession
	if err := packets.setup(instance, "global"); err != nil {
		t.Fatal(err)
	}
	if err := instance.Start(); err != nil {
		t.Fatal(err)
	}
	manager := instance.GetFeature(outbound.ManagerType()).(outbound.Manager)
	if d := manager.GetDefaultHandler(); d == nil || d.Tag() != "selected" {
		t.Fatal("the line replaced the main outbound")
	}
	h := manager.GetHandler("app-a")
	if h == nil {
		t.Fatal("no outbound for the V2 line")
	}
	// While the line is down its traffic waits, then ends: it never takes another node.
	ctx, cancel := context.WithCancel(session.ContextWithOutbounds(context.Background(),
		[]*session.Outbound{{Target: xnet.TCPDestination(xnet.DomainAddress("site.invalid"), 443)}}))
	up, _ := pipe.New()
	down, writer := pipe.New()
	done := make(chan struct{})
	go func() { h.Dispatch(ctx, &transport.Link{Reader: up, Writer: writer}); close(done) }()
	select {
	case <-done:
		t.Fatal("the flow did not wait for the line")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the flow outlived its context")
	}
	if b, err := down.ReadMultiBuffer(); err == nil {
		t.Fatalf("unexpected answer %v", b)
	}
}
