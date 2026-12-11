package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/xtls/libxray/subscriptions"
	"github.com/xtls/xray-core/app/proxyman"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/infra/conf"
	"github.com/xtls/xray-core/transport/internet"
	"github.com/xtls/xray-core/transport/internet/tls"
)

// A missing field means that step did not run.
type checkupResult struct {
	Network    *bool  `json:"network,omitempty"`    // a well-known site answered directly
	Skew       *int64 `json:"skew,omitempty"`       // seconds this computer is ahead of that site
	DNS        *bool  `json:"dns,omitempty"`        // the node's domain resolved
	Reach      *bool  `json:"reach,omitempty"`      // the node's TCP port accepted a connection
	Handshake  *bool  `json:"handshake,omitempty"`  // the node completed its TLS, Reality or QUIC handshake
	Latency    *int64 `json:"latency,omitempty"`    // handshake time in ms
	QUIC       bool   `json:"quic,omitempty"`       // the node runs over UDP
	UDPBlocked bool   `json:"udpBlocked,omitempty"` // UDP nodes fail while TCP nodes of the same subscription work
	Through    *bool  `json:"through,omitempty"`    // a page loaded through the running connection
}

// Plain HTTP: a clock that is days off would fail certificate checks, and only the Date header is read.
var checkupClockSites = []string{"http://www.baidu.com/", "http://www.qq.com/", "http://www.msftconnecttest.com/connecttest.txt"}
var checkupThroughURL = "https://cp.cloudflare.com/generate_204"

func ptr[T any](v T) *T { return &v }

func checkupClient(proxy *url.URL, timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if proxy != nil {
		transport.Proxy = http.ProxyURL(proxy)
	} else {
		// The system dialer carries the TUN egress control, so this stays off the tunnel.
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			dest, err := xnet.ParseDestination("tcp:" + addr)
			if err != nil {
				return nil, err
			}
			return internet.DialSystem(ctx, dest, nil)
		}
	}
	return &http.Client{Transport: transport, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func checkClock(ctx context.Context, r *checkupResult) {
	client := checkupClient(nil, 3*time.Second)
	defer client.CloseIdleConnections()
	r.Network = ptr(false)
	for _, site := range checkupClockSites {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, site, nil)
		if err != nil {
			continue
		}
		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		resp.Body.Close()
		*r.Network = true
		if date, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
			// The server stamped the reply about halfway through the round trip.
			middle := start.Add(time.Since(start) / 2)
			r.Skew = ptr(int64(middle.Sub(date).Round(time.Second) / time.Second))
			return
		}
	}
}

func checkThrough(ctx context.Context, port int, r *checkupResult) {
	proxy := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}
	client := checkupClient(proxy, 6*time.Second)
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checkupThroughURL, nil)
	if err != nil {
		r.Through = ptr(false)
		return
	}
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
	r.Through = ptr(err == nil && resp.StatusCode == http.StatusNoContent)
}

// usesQUIC matches the transports probeSubscription dials over UDP.
func usesQUIC(node subscriptions.Node) bool {
	var config conf.OutboundDetourConfig
	out, err := buildSubscriptionOutbound(node, &config, "selected")
	if err != nil {
		return false
	}
	sender, err := out.SenderSettings.GetInstance()
	if err != nil {
		return false
	}
	stream, err := internet.ToMemoryStreamConfig(sender.(*proxyman.SenderConfig).StreamSettings)
	if err != nil {
		return false
	}
	secure := tls.ConfigFromStreamSettings(stream)
	return stream.ProtocolName == "hysteria" ||
		stream.ProtocolName == "splithttp" && secure != nil && slices.Equal(secure.NextProtocol, []string{"h3"})
}

func nodeDestination(node subscriptions.Node) (xnet.Destination, error) {
	var config conf.OutboundDetourConfig
	out, err := buildSubscriptionOutbound(node, &config, "selected")
	if err != nil {
		return xnet.Destination{}, err
	}
	return subscriptionEndpoint(out)
}

func checkSubscriptionNode(ctx context.Context, nodes []subscriptions.Node, index int, r *checkupResult) {
	node := nodes[index]
	if link, ok := subscriptions.V2Invite(node); ok {
		handshake, cancel := context.WithTimeout(ctx, nodeTimeout)
		start := time.Now()
		err := probeV2Invite(handshake, link)
		cancel()
		r.Reach, r.Handshake = ptr(err == nil), ptr(err == nil)
		if err == nil {
			r.Latency = ptr(time.Since(start).Milliseconds())
		}
		return
	}
	dest, err := nodeDestination(node)
	if err != nil {
		r.Handshake = ptr(false)
		return
	}
	if dest.Address.Family().IsDomain() {
		lookup, cancel := context.WithTimeout(ctx, nodeTimeout)
		ips, err := net.DefaultResolver.LookupNetIP(lookup, "ip", dest.Address.Domain())
		cancel()
		r.DNS = ptr(err == nil && len(ips) > 0)
		if !*r.DNS {
			return
		}
	}
	r.QUIC = usesQUIC(node)
	if !r.QUIC {
		dial, cancel := context.WithTimeout(ctx, nodeTimeout)
		conn, err := internet.DialSystem(dial, dest, nil)
		cancel()
		r.Reach = ptr(err == nil)
		if err != nil {
			return
		}
		conn.Close()
	}
	handshake, cancel := context.WithTimeout(ctx, nodeTimeout)
	start := time.Now()
	err = probeSubscription(handshake, node)
	cancel()
	r.Handshake = ptr(err == nil)
	if err == nil {
		r.Latency = ptr(time.Since(start).Milliseconds())
		return
	}
	if r.QUIC {
		// A network that drops UDP fails every QUIC node. One working TCP node shows that.
		var others []int
		for i, n := range nodes {
			if i != index && len(others) < 3 && !usesQUIC(n) {
				others = append(others, i)
			}
		}
		var wg sync.WaitGroup
		var once sync.Once
		for _, i := range others {
			wg.Add(1)
			go func() {
				defer wg.Done()
				probe, cancel := context.WithTimeout(ctx, nodeTimeout)
				defer cancel()
				if probeSubscription(probe, nodes[i]) == nil {
					once.Do(func() { r.UDPBlocked = true })
				}
			}()
		}
		wg.Wait()
	}
}

// checkup looks at the computer's network and the chosen node, step by step,
// so the window can say where a failing connection stops.
func checkup(sourceID, nodeID string, v2 bool, port int) string {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	base := os.Getenv("LOCALAPPDATA")
	if !filepath.IsAbs(base) {
		return "subscription_storage"
	}
	dir := filepath.Join(base, "Nexus", "desktop")
	var nodes []subscriptions.Node
	index := -1
	if sourceID != "" {
		source, err := loadSource(filepath.Join(dir, "subscriptions"), sourceID)
		if err != nil {
			return subscriptionError(err)
		}
		nodes = source.Nodes
		for i, n := range nodes {
			if choiceID(sourceID, n) == nodeID {
				index = i
			}
		}
		if index < 0 {
			return "subscription_changed"
		}
	}
	if err := protectTunEgress(); err != nil {
		return "generic"
	}
	var r checkupResult
	var wg sync.WaitGroup
	var clock, node, through checkupResult
	wg.Add(1)
	go func() { defer wg.Done(); checkClock(ctx, &clock) }()
	if index >= 0 || v2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v2 {
				probe, cancel := context.WithTimeout(ctx, nodeTimeout)
				start := time.Now()
				err := probeRegisteredV2(probe, dir)
				cancel()
				node.Handshake = ptr(err == nil)
				if err == nil {
					node.Latency = ptr(time.Since(start).Milliseconds())
				}
				return
			}
			checkSubscriptionNode(ctx, nodes, index, &node)
		}()
	}
	if port > 0 {
		wg.Add(1)
		go func() { defer wg.Done(); checkThrough(ctx, port, &through) }()
	}
	wg.Wait()
	r.Network, r.Skew = clock.Network, clock.Skew
	r.DNS, r.Reach, r.Handshake, r.Latency, r.QUIC, r.UDPBlocked = node.DNS, node.Reach, node.Handshake, node.Latency, node.QUIC, node.UDPBlocked
	r.Through = through.Through
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		return "generic"
	}
	return ""
}
