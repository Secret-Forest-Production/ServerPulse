package netutil

import (
	"net"
	"net/netip"
	"testing"
)

func TestIsAllowedPeer(t *testing.T) {
	tests := map[string]bool{
		"100.64.0.1":             true,
		"100.127.255.254":        true,
		"100.128.0.1":            false,
		"192.168.1.10":           false,
		"8.8.8.8":                false,
		"127.0.0.1":              true,
		"::1":                    true,
		"fd7a:115c:a1e0::1":      true,
		"fd7a:115c:a1e1::1":      false,
		"::ffff:100.100.100.100": true,
	}
	for in, want := range tests {
		if got := IsAllowedPeer(netip.MustParseAddr(in)); got != want {
			t.Errorf("IsAllowedPeer(%s) = %v, want %v", in, got, want)
		}
	}
}

func TestPeerIP(t *testing.T) {
	ip, ok := PeerIP(&net.TCPAddr{IP: net.ParseIP("100.64.0.5"), Port: 1234})
	if !ok || ip != netip.MustParseAddr("100.64.0.5") {
		t.Fatalf("got %v %v", ip, ok)
	}
	if _, ok := PeerIP(nil); ok {
		t.Fatal("nil addr should not parse")
	}
}

func TestCheckBindHost(t *testing.T) {
	for in, wantErr := range map[string]bool{
		"100.64.0.11:7443": false,
		"127.0.0.1:7443":   false,
		"tailscale:7443":   false,
		"0.0.0.0:7443":     true,
		"192.168.1.5:7443": true,
		"stb-1:7443":       true,
	} {
		if err := CheckBindHost(in); (err != nil) != wantErr {
			t.Errorf("CheckBindHost(%s) err = %v, wantErr %v", in, err, wantErr)
		}
	}
}
