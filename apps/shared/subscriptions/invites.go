package subscriptions

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// V2Prefix starts a Nexus V2 invitation. Panels that run Nexus V2 nodes put one
// per node in the subscription they give Nexus; the app enrolls with it on first
// use. Parse ignores these lines, so its output stays the same everywhere.
const V2Prefix = "nexus://invite/v2#"

// V2Protocol marks a subscription node that is a V2 invitation; its Outbound is
// {"invite": "<link>"}.
const V2Protocol = "nexus-v2"

// V2Invites returns the V2 invitations in a subscription as nodes, in order.
// Only the name is read here; enrollment checks the rest of the invitation.
func V2Invites(data []byte) []Node {
	if len(data) > MaxBytes || !utf8.Valid(data) {
		return nil
	}
	raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(data)), "\ufeff"))
	if decoded, err := decode64(raw); err == nil && utf8.Valid(decoded) {
		raw = strings.TrimSpace(string(decoded))
	}
	var out []Node
	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.TrimSpace(line)
		encoded, ok := strings.CutPrefix(line, V2Prefix)
		if !ok || len(line) > 8192 || len(out) >= 256 {
			continue
		}
		body, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
		if err != nil {
			continue
		}
		var invite struct {
			V    int    `json:"v"`
			Name string `json:"name"`
		}
		if json.Unmarshal(body, &invite) != nil || invite.V != 2 || len(invite.Name) > 128 ||
			strings.IndexFunc(invite.Name, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) >= 0 {
			continue
		}
		outbound, _ := json.Marshal(map[string]string{"invite": line})
		out = append(out, Node{Name: invite.Name, Protocol: V2Protocol, Outbound: outbound})
	}
	return out
}

// V2Invite is the invitation link of a V2Protocol node.
func V2Invite(n Node) (string, bool) {
	if n.Protocol != V2Protocol {
		return "", false
	}
	var o struct {
		Invite string `json:"invite"`
	}
	if json.Unmarshal(n.Outbound, &o) != nil || !strings.HasPrefix(o.Invite, V2Prefix) {
		return "", false
	}
	return o.Invite, true
}
