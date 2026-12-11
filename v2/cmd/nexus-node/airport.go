package main

import (
	"encoding/json"
	"errors"
	"flag"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/caddyserver/caddy/v2"
)

// airportConfig serves one IP-mode V2 node whose accounts come from a panel.
// The directory holds the IP certificate, users.json from the panel's agent,
// devices.json and usage.json.
func airportConfig(dir string, ip netip.Addr, port int, allow []string) ([]byte, error) {
	if !filepath.IsAbs(dir) || !ip.IsValid() || ip.IsUnspecified() || ip.Zone() != "" || port < 1 || port > 65535 {
		return nil, errors.New("usage: nexus-node airport -dir ABSOLUTE_DIR -ip PUBLIC_IP -port PORT")
	}
	type object = map[string]any
	host := ip.Unmap().String()
	site := object{"handler": "static_response", "headers": object{"Content-Type": []string{"text/plain; charset=utf-8"}}, "body": "Welcome.\n"}
	nexus := object{"handler": "nexus", "authority": net.JoinHostPort(host, strconv.Itoa(port)), "airport_dir": dir}
	if len(allow) > 0 {
		nexus["allow_exact"] = allow
	}
	routes := []object{
		{"handle": []object{nexus}},
		{"match": []object{{"path": []string{"/"}, "method": []string{"HEAD", "GET"}}}, "handle": []object{site}},
		{"handle": []object{{"handler": "static_response", "status_code": 404}}},
	}
	node := object{
		"listen":                  []string{":" + strconv.Itoa(port)},
		"protocols":               []string{"h1", "h2", "h3"},
		"enable_datagrams":        true,
		"automatic_https":         object{"disable": true},
		"tls_connection_policies": []object{{"protocol_min": "tls1.3", "default_sni": host}},
		"routes":                  routes,
	}
	return json.Marshal(object{
		"admin":   object{"disabled": true},
		"storage": object{"module": "file_system", "root": filepath.Join(dir, "caddy")},
		"apps": object{
			"tls":  object{"automation": object{"policies": []object{{"get_certificate": []object{{"via": "nexus_ip", "ip": host, "directory": dir}}}}}},
			"http": object{"servers": object{"node": node}},
		},
	})
}

func runAirport(args []string) error {
	fs := flag.NewFlagSet("airport", flag.ContinueOnError)
	dir := fs.String("dir", "", "absolute state directory")
	ip := fs.String("ip", "", "public IP address")
	port := fs.Int("port", 0, "TCP and UDP port")
	allow := fs.String("allow-exact", "", "lab only: comma-separated private destinations to allow")
	if err := fs.Parse(args); err != nil {
		return err
	}
	addr, _ := netip.ParseAddr(*ip)
	var exact []string
	if *allow != "" {
		exact = strings.Split(*allow, ",")
	}
	cfg, err := airportConfig(*dir, addr, *port, exact)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(*dir, 0700); err != nil {
		return err
	}
	if err = caddy.Load(cfg, true); err != nil {
		return err
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	return caddy.Stop()
}
