package subscriptions

import (
	"bytes"
	"strings"
	"testing"
)

// Self-signed servers (流光's Hysteria2 without a public certificate) ask to skip the CA
// check and pin the certificate instead; the node connects with the pin alone.
func TestSubscriptionPinnedSelfSigned(t *testing.T) {
	pin := strings.Repeat("ab", 32)
	for _, in := range []string{
		"hysteria2://pw@hy.test:443/?sni=hy.test&insecure=1&pinSHA256=" + pin + "#hy",
		"proxies: [{name: hy, type: hysteria2, server: hy.test, port: 443, password: pw, sni: hy.test, skip-cert-verify: true, fingerprint: " + pin + "}]",
	} {
		nodes, err := Parse([]byte(in))
		if err != nil || len(nodes) != 1 {
			t.Fatalf("%s: %v", in, err)
		}
		if !bytes.Contains(nodes[0].Outbound, []byte(pin)) || bytes.Contains(bytes.ToLower(nodes[0].Outbound), []byte("insecure")) {
			t.Fatalf("pin not carried over: %s", nodes[0].Outbound)
		}
	}
	for _, in := range []string{
		"hysteria2://pw@hy.test:443/?sni=hy.test&insecure=1#hy",
		"proxies: [{name: hy, type: hysteria2, server: hy.test, port: 443, password: pw, skip-cert-verify: true}]",
	} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Fatalf("accepted an unpinned node that skips the check: %s", in)
		}
	}
}
