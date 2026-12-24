package main

import (
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/routing"
	routesession "github.com/xtls/xray-core/features/routing/session"
	"github.com/xtls/xray-core/proxy/freedom"
)

const (
	testSub   = "0123456789abcdef0123456789abcdef"
	testNode  = "fedcba9876543210fedcba9876543210"
	otherNode = "00000000000000000000000000000001"
	thirdNode = "00000000000000000000000000000002"
)

func testExe(t *testing.T) string {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Base(exe)
}

// testAppRoutes sends this test binary through "app-a" and site.invalid (and claude.exe) through "app-b".
func testAppRoutes(t *testing.T) *appRoutes {
	t.Helper()
	rules := []appRule{
		// Listed first, but the site rule must still win for the site.
		{Apps: []string{testExe(t)}, SubscriptionID: testSub, NodeID: thirdNode},
		{Apps: []string{"claude.exe"}, Domains: []string{"site.invalid"}, SubscriptionID: testSub, NodeID: testNode},
		// Same node as the connection itself: no outbound, no rule.
		{Apps: []string{"other.exe"}, SubscriptionID: testSub, NodeID: otherNode},
	}
	if !validAppRules(rules) {
		t.Fatal("valid rules refused")
	}
	built := 0
	a, code := buildAppRoutes(rules, testSub, otherNode, func(sub, node, tag string) (*core.OutboundHandlerConfig, string, string) {
		built++
		return &core.OutboundHandlerConfig{Tag: tag, ProxySettings: serial.ToTypedMessage(&freedom.Config{})}, "", ""
	})
	if code != "" || a == nil || built != 2 || len(a.outbounds) != 2 {
		t.Fatalf("built %d outbounds, code %q", built, code)
	}
	if _, ok := a.apps["other"]; ok {
		t.Fatal("a rule for the node in use was kept")
	}
	return a
}

func TestTunAppRuleValidation(t *testing.T) {
	ok := appRule{Apps: []string{"Claude.exe"}, SubscriptionID: testSub, NodeID: testNode}
	for _, bad := range []appRule{
		{SubscriptionID: testSub, NodeID: testNode},
		{Apps: []string{`C:\x\claude.exe`}, SubscriptionID: testSub, NodeID: testNode},
		{Apps: []string{"self/"}, SubscriptionID: testSub, NodeID: testNode},
		{Apps: []string{".exe"}, SubscriptionID: testSub, NodeID: testNode},
		{Domains: []string{"Claude.ai"}, SubscriptionID: testSub, NodeID: testNode},
		{Domains: []string{".claude.ai"}, SubscriptionID: testSub, NodeID: testNode},
		{Apps: []string{"claude"}, SubscriptionID: "x", NodeID: testNode},
	} {
		if validAppRules([]appRule{ok, bad}) {
			t.Errorf("accepted %+v", bad)
		}
	}
	if !validAppRules([]appRule{ok, {Domains: []string{"claude.ai", "anthropic.com"}, SubscriptionID: testSub, NodeID: testNode}}) {
		t.Error("refused valid rules")
	}
	if a, code := buildAppRoutes(nil, "", "", nil); a != nil || code != "" {
		t.Error("no rules built routes")
	}
}

func TestTunAppRouting(t *testing.T) {
	appRouting = testAppRoutes(t)
	defer func() { appRouting = nil }()
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.DialTCP("tcp4", nil, ln.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	mine := xnet.DestinationFromAddr(client.LocalAddr())
	nobody := xnet.TCPDestination(xnet.LocalHostIP, 1) // no socket owns it

	for _, mode := range []string{"split", "global"} {
		cfg, err := proxyConfig(21808, 21809, mode)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Inbound = nil
		instance, err := core.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		r := instance.GetFeature(routing.RouterType()).(routing.Router)
		pick := func(src *xnet.Destination, target string) string {
			dest, err := xnet.ParseDestination(target)
			if err != nil {
				t.Fatal(err)
			}
			ctx := &routesession.Context{Outbound: &session.Outbound{Target: dest}}
			if src != nil {
				ctx.Inbound = &session.Inbound{Tag: "http", Source: *src}
			}
			route, err := r.PickRoute(ctx)
			if err != nil {
				return "selected"
			}
			return route.GetOutboundTag()
		}
		domestic := map[string]string{"split": "direct", "global": "selected"}[mode]
		for _, tc := range []struct {
			src          *xnet.Destination
			target, want string
		}{
			{nil, "tcp:site.invalid:443", "app-b"},
			{nil, "tcp:api.site.invalid:443", "app-b"},
			{&mine, "tcp:api.site.invalid:443", "app-b"}, // the site rule wins over the program rule
			{nil, "tcp:notsite.invalid:443", "selected"},
			{nil, "tcp:www.baidu.com:443", domestic},
			{&mine, "tcp:www.cloudflare.com:443", "app-a"},
			{&mine, "tcp:www.baidu.com:443", "app-a"},
			{&mine, "tcp:192.168.1.10:80", "direct"},
			{&mine, "tcp:127.0.0.1:80", "direct"},
			{&nobody, "tcp:www.cloudflare.com:443", "selected"},
			{nil, "udp:192.168.1.1:53", map[string]string{"split": "split-dns", "global": "selected"}[mode]},
		} {
			if got := pick(tc.src, tc.target); got != tc.want {
				t.Errorf("%s from %v: got %s want %s", tc.target, tc.src, got, tc.want)
			}
		}
		instance.Close()
	}

	// TUN flows: found by socket owner in any state, cached per source.
	public, _ := xnet.ParseDestination("tcp:1.1.1.1:443")
	lan, _ := xnet.ParseDestination("tcp:192.168.1.1:443")
	if got := appRouting.owner(mine, public); got != "app-a" {
		t.Fatalf("own TCP flow went %q", got)
	}
	if got := appRouting.owner(mine, lan); got != "" {
		t.Fatalf("LAN flow went %q", got)
	}
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	port := udp.LocalAddr().(*net.UDPAddr).Port
	src := xnet.UDPDestination(xnet.ParseAddress("10.255.0.2"), xnet.Port(port))
	if got := appRouting.owner(src, public); got != "app-a" {
		t.Fatalf("own wildcard UDP flow went %q", got)
	}
	if pid, err := socketOwner(false, netip.MustParseAddrPort(client.LocalAddr().String())); err != nil || pid != uint32(os.Getpid()) {
		t.Fatalf("TCP owner %d, %v", pid, err)
	}
	if _, err := socketOwner(false, netip.MustParseAddrPort("127.0.0.1:1")); err == nil {
		t.Fatal("found an owner for an unused port")
	}
	if name := appRouting.processName(uint32(os.Getpid()), time.Now()); name != strings.ToLower(strings.TrimSuffix(testExe(t), ".exe")) {
		t.Fatalf("process name %q", name)
	}
}
