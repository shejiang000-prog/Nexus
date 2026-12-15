package mobile

import (
	"context"

	"github.com/xtls/libxray/internal/nexusv2/udp"
)

// Use the flow's context even for large packets that require a normal open.
func OpenTunnelUDP(ctx context.Context, c *Client, target string, first []byte) (*Association, bool, error) {
	if udp.InteractiveSize(len(first)) {
		a, err := c.client.OpenInteractiveUDP(ctx, target, first)
		if err != nil {
			return nil, false, err
		}
		return &Association{a}, true, nil
	}
	a, err := c.client.OpenUDP(ctx, target)
	if err != nil {
		return nil, false, err
	}
	return &Association{a}, false, nil
}

// OpenTunnelDNS uses the Go dispatch context so a closed TUN flow cancels its CONNECT.
// gomobile does not bind context.Context. The Java Client surface stays unchanged.
func OpenTunnelDNS(ctx context.Context, c *Client, target string, first []byte) (*Association, error) {
	a, err := c.client.OpenDNS(ctx, target, first)
	if err != nil {
		return nil, err
	}
	return &Association{a}, nil
}
