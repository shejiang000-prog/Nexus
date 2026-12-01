package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestCheckupClockAndThrough(t *testing.T) {
	ahead := 100 * time.Second
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().Add(-ahead).UTC().Format(http.TimeFormat))
	}))
	defer site.Close()
	oldSites := checkupClockSites
	defer func() { checkupClockSites = oldSites }()

	checkupClockSites = []string{"http://127.0.0.1:1/", site.URL}
	var r checkupResult
	checkClock(context.Background(), &r)
	if r.Network == nil || !*r.Network || r.Skew == nil || *r.Skew < 98 || *r.Skew > 102 {
		t.Fatalf("clock check = %+v", r)
	}

	checkupClockSites = []string{"http://127.0.0.1:1/"}
	r = checkupResult{}
	checkClock(context.Background(), &r)
	if r.Network == nil || *r.Network || r.Skew != nil {
		t.Fatalf("offline clock check = %+v", r)
	}

	status := http.StatusNoContent
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "nexus.invalid" {
			t.Errorf("proxy saw %q", r.URL)
		}
		w.WriteHeader(status)
	}))
	defer proxy.Close()
	oldThrough := checkupThroughURL
	checkupThroughURL = "http://nexus.invalid/generate_204"
	defer func() { checkupThroughURL = oldThrough }()
	_, port, _ := net.SplitHostPort(proxy.Listener.Addr().String())
	n, _ := strconv.Atoi(port)
	r = checkupResult{}
	checkThrough(context.Background(), n, &r)
	if r.Through == nil || !*r.Through {
		t.Fatalf("through check = %+v", r)
	}
	status = http.StatusBadGateway
	r = checkupResult{}
	checkThrough(context.Background(), n, &r)
	if r.Through == nil || *r.Through {
		t.Fatalf("failing through check = %+v", r)
	}
}
