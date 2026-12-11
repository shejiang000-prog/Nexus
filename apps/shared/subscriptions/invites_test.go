package subscriptions

import (
	"encoding/base64"
	"testing"
)

func TestV2Invites(t *testing.T) {
	enc := base64.RawURLEncoding.EncodeToString
	link := V2Prefix + enc([]byte(`{"v":2,"host":"203.0.113.10","port":8443,"invite":"x","pin":"y","name":"香港 1"}`))
	bad := V2Prefix + enc([]byte(`{"v":3,"name":"x"}`))
	mixed := "hysteria2://pw@1.2.3.4:443/?sni=a.test#fast\n" + link + "\n" + bad + "\n"
	for _, body := range []string{mixed, base64.StdEncoding.EncodeToString([]byte(mixed))} {
		got := V2Invites([]byte(body))
		if len(got) != 1 || got[0].Name != "香港 1" || got[0].Protocol != V2Protocol {
			t.Fatalf("invites: %+v", got)
		}
		if l, ok := V2Invite(got[0]); !ok || l != link {
			t.Fatal("link lost")
		}
		// Parse still sees only the Xray node.
		if nodes, err := Parse([]byte(body)); err != nil || len(nodes) != 1 || nodes[0].Protocol == V2Protocol {
			t.Fatalf("parse: %v %+v", err, nodes)
		}
	}
	// A subscription of V2 lines only has no Xray nodes but its invitations.
	second := V2Prefix + enc([]byte(`{"v":2,"host":"1.2.3.4","port":1,"invite":"x","pin":"y","name":"日本"}`))
	only := base64.StdEncoding.EncodeToString([]byte(link + "\n" + second))
	if got := V2Invites([]byte(only)); len(got) != 2 || got[1].Name != "日本" {
		t.Fatalf("V2-only subscription: %+v", got)
	}
}
