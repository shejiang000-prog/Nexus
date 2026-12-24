package main

import (
	"errors"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"github.com/xtls/libxray/subscriptions"
	"github.com/xtls/libxray/v2vpn"
	"github.com/xtls/xray-core/app/router"
	"github.com/xtls/xray-core/common/geodata"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf"
	"golang.org/x/sys/windows"
)

// An appRule sends the listed programs and sites through a subscription node of their own,
// e.g. Claude and Claude Code through a US node while everything else uses the chosen node.
type appRule struct {
	Apps           []string `json:"apps"`
	Domains        []string `json:"domains"`
	SubscriptionID string   `json:"subscriptionId"`
	NodeID         string   `json:"nodeId"`
}

type appRoutes struct {
	outbounds []*core.OutboundHandlerConfig
	lines     []*v2Line
	rules     []*router.RoutingRule
	// Program name (lowercase, without .exe) -> outbound tag.
	apps map[string]string

	mu    sync.Mutex
	flows map[string]flowOwner
	names map[uint32]flowOwner
}

type flowOwner struct {
	value string
	until time.Time
}

// Built once per connection, before the proxy starts.
var appRouting *appRoutes

func isAppTag(tag string) bool { return strings.HasPrefix(tag, "app-") }

func appName(name string) (string, bool) {
	if len(name) > 64 || strings.ContainsAny(name, `/\:*?"<>|`) {
		return "", false
	}
	for _, c := range name {
		if c < 0x20 || c == 0x7f {
			return "", false
		}
	}
	if len(name) >= 4 && strings.EqualFold(name[len(name)-4:], ".exe") {
		name = name[:len(name)-4]
	}
	return name, strings.Trim(name, ". ") != ""
}

func validDomain(d string) bool {
	if len(d) == 0 || len(d) > 253 || strings.HasPrefix(d, ".") || strings.HasSuffix(d, ".") || strings.Contains(d, "..") {
		return false
	}
	for _, c := range d {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

func validAppRules(rules []appRule) bool {
	if len(rules) > 16 {
		return false
	}
	for _, r := range rules {
		if !validSourceID(r.SubscriptionID) || !validSourceID(r.NodeID) || len(r.Apps) > 16 || len(r.Domains) > 64 || len(r.Apps)+len(r.Domains) == 0 {
			return false
		}
		for _, a := range r.Apps {
			if _, ok := appName(a); !ok {
				return false
			}
		}
		for _, d := range r.Domains {
			if !validDomain(d) {
				return false
			}
		}
	}
	return true
}

// newAppRoutes builds one outbound (or V2 line) per distinct node. A rule for the node already in use
// adds nothing: that traffic already leaves through it.
func newAppRoutes(rules []appRule, mainSub, mainNode string) (*appRoutes, string) {
	return buildAppRoutes(rules, mainSub, mainNode, subscriptionOutbound)
}

// subscriptionOutbound returns the node's outbound, or the invitation of a V2 line.
func subscriptionOutbound(sub, node, tag string) (*core.OutboundHandlerConfig, string, string) {
	n, err := subscriptionNode(sub, node)
	if errors.Is(err, errSubChanged) {
		return nil, "", "app_node"
	} else if err != nil {
		return nil, "", subscriptionError(err)
	}
	if invite, ok := subscriptions.V2Invite(n); ok {
		return nil, invite, ""
	}
	var config conf.OutboundDetourConfig
	out, err := buildSubscriptionOutbound(n, &config, tag)
	if err != nil {
		return nil, "", "subscription_format"
	}
	return out, "", ""
}

func buildAppRoutes(rules []appRule, mainSub, mainNode string, outbound func(sub, node, tag string) (*core.OutboundHandlerConfig, string, string)) (*appRoutes, string) {
	if len(rules) == 0 {
		return nil, ""
	}
	a := &appRoutes{apps: map[string]string{}, flows: map[string]flowOwner{}, names: map[uint32]flowOwner{}}
	tags := map[string]string{}
	var programs []*router.RoutingRule
	for _, r := range rules {
		if r.SubscriptionID == mainSub && r.NodeID == mainNode {
			continue
		}
		key := r.SubscriptionID + "/" + r.NodeID
		tag, ok := tags[key]
		if !ok {
			tag = "app-" + string(rune('a'+len(tags)))
			out, invite, code := outbound(r.SubscriptionID, r.NodeID, tag)
			if code != "" {
				return nil, code
			}
			tags[key] = tag
			if invite != "" {
				a.lines = append(a.lines, &v2Line{invite: invite, line: v2vpn.NewLine(tag)})
			} else {
				a.outbounds = append(a.outbounds, out)
			}
		}
		target := &router.RoutingRule_Tag{Tag: tag}
		if len(r.Apps) > 0 {
			// Matched by Xray for SOCKS/HTTP clients; TUN flows are matched in owner().
			var names []string
			for _, app := range r.Apps {
				name, _ := appName(app)
				a.apps[strings.ToLower(name)] = tag
				// Xray compares names case-sensitively; cover claude/Claude/CLAUDE.
				lower := strings.ToLower(name)
				first, size := utf8.DecodeRuneInString(lower)
				names = append(names, name, lower, string(unicode.ToUpper(first))+lower[size:], strings.ToUpper(lower))
			}
			programs = append(programs, &router.RoutingRule{TargetTag: target, Process: names})
		}
		if len(r.Domains) > 0 {
			rule := &router.RoutingRule{TargetTag: target}
			for _, d := range r.Domains {
				rule.Domain = append(rule.Domain, &geodata.DomainRule{Value: &geodata.DomainRule_Custom{Custom: &geodata.Domain{Type: geodata.Domain_Domain, Value: d}}})
			}
			a.rules = append(a.rules, rule)
		}
	}
	// A site rule wins over a program rule: claude.ai keeps Claude's node in every program.
	a.rules = append(a.rules, programs...)
	if len(tags) == 0 {
		return nil, ""
	}
	return a, ""
}

// apply adds the outbounds and puts the rules after the DNS rule, behind the local network.
func (a *appRoutes) apply(cfg *core.Config, r *router.Config) {
	cfg.Outbound = append(cfg.Outbound, a.outbounds...)
	local := &router.RoutingRule{TargetTag: &router.RoutingRule_Tag{Tag: "direct"}}
	for _, p := range localNetworks {
		cidr := &geodata.CIDR{Ip: p.Addr().AsSlice(), Prefix: uint32(p.Bits())}
		local.Ip = append(local.Ip, &geodata.IPRule{Value: &geodata.IPRule_Custom{Custom: &geodata.CIDRRule{Cidr: cidr}}})
	}
	rules := append([]*router.RoutingRule{r.Rule[0], local}, a.rules...)
	r.Rule = append(rules, r.Rule[1:]...)
}

var localNetworks = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"), netip.MustParsePrefix("fe80::/10"),
}

// owner returns the outbound for a TUN flow from a listed program, or "".
func (a *appRoutes) owner(src, dst xnet.Destination) string {
	if a == nil || len(a.apps) == 0 || !src.Address.Family().IsIP() {
		return ""
	}
	if dst.Address.Family().IsIP() {
		ip, _ := netip.AddrFromSlice(dst.Address.IP())
		for _, p := range localNetworks {
			if p.Contains(ip.Unmap()) {
				return ""
			}
		}
	}
	local, _ := netip.AddrFromSlice(src.Address.IP())
	key := src.Network.SystemString() + "|" + src.NetAddr()
	now := time.Now()
	a.mu.Lock()
	if f, ok := a.flows[key]; ok && now.Before(f.until) {
		a.mu.Unlock()
		return f.value
	}
	a.mu.Unlock()
	tag := ""
	if pid, err := socketOwner(src.Network == xnet.Network_UDP, netip.AddrPortFrom(local.Unmap(), uint16(src.Port))); err == nil {
		tag = a.apps[a.processName(pid, now)]
	}
	a.mu.Lock()
	if len(a.flows) > 4096 {
		clear(a.flows)
	}
	// A UDP flow keeps its source port; TCP source ports are not reused this quickly.
	a.flows[key] = flowOwner{tag, now.Add(10 * time.Second)}
	a.mu.Unlock()
	return tag
}

func (a *appRoutes) processName(pid uint32, now time.Time) string {
	a.mu.Lock()
	if n, ok := a.names[pid]; ok && now.Before(n.until) {
		a.mu.Unlock()
		return n.value
	}
	a.mu.Unlock()
	name := ""
	if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid); err == nil {
		buf := make([]uint16, windows.MAX_LONG_PATH)
		size := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) == nil {
			name, _ = appName(filepath.Base(windows.UTF16ToString(buf[:size])))
			name = strings.ToLower(name)
		}
		windows.CloseHandle(h)
	}
	a.mu.Lock()
	if len(a.names) > 1024 {
		clear(a.names)
	}
	a.names[pid] = flowOwner{name, now.Add(30 * time.Second)}
	a.mu.Unlock()
	return name
}

var (
	iphlpapi            = windows.NewLazySystemDLL("iphlpapi.dll")
	getExtendedTcpTable = iphlpapi.NewProc("GetExtendedTcpTable")
	getExtendedUdpTable = iphlpapi.NewProc("GetExtendedUdpTable")
)

// socketOwner finds the process owning a local socket in any state but LISTEN; a TUN flow
// can still be in SYN_SENT when it is routed.
func socketOwner(udp bool, local netip.AddrPort) (uint32, error) {
	family, class, proc := uint32(windows.AF_INET), uintptr(5), getExtendedTcpTable // TCP_TABLE_OWNER_PID_ALL
	if udp {
		class, proc = 1, getExtendedUdpTable // UDP_TABLE_OWNER_PID
	}
	// Row size, then offsets of local address, local port, PID and (TCP only) state.
	size, addrAt, addrLen, portAt, pidAt, stateAt := 24, 4, 4, 8, 20, 0
	if local.Addr().Is6() {
		family = windows.AF_INET6
		size, addrAt, addrLen, portAt, pidAt, stateAt = 56, 0, 16, 20, 52, 48
		if udp {
			size, portAt, pidAt = 28, 20, 24
		}
	} else if udp {
		size, addrAt, portAt, pidAt = 12, 0, 4, 8
	}
	var table []byte
	for n := uint32(16 * 1024); ; {
		table = make([]byte, n)
		r, _, _ := proc.Call(uintptr(unsafe.Pointer(&table[0])), uintptr(unsafe.Pointer(&n)), 0, uintptr(family), class, 0)
		if r == 0 {
			break
		}
		if r != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
			return 0, syscall.Errno(r)
		}
	}
	count := int(*(*uint32)(unsafe.Pointer(&table[0])))
	for i := range count {
		off := 4 + i*size
		if off+size > len(table) {
			break
		}
		row := table[off : off+size]
		if !udp && *(*uint32)(unsafe.Pointer(&row[stateAt])) == 2 { // MIB_TCP_STATE_LISTEN
			continue
		}
		port := uint16(row[portAt])<<8 | uint16(row[portAt+1])
		if port != local.Port() {
			continue
		}
		addr, _ := netip.AddrFromSlice(row[addrAt : addrAt+addrLen])
		// An unbound UDP socket shows the wildcard address.
		if addr.Unmap() == local.Addr() || udp && addr.IsUnspecified() {
			return *(*uint32)(unsafe.Pointer(&row[pidAt])), nil
		}
	}
	return 0, errors.New("socket owner not found")
}
