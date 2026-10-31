// Package netutil holds Tailscale-aware address helpers.
package netutil

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
)

var (
	tailscaleV4 = netip.MustParsePrefix("100.64.0.0/10")
	tailscaleV6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

// IsTailscale reports whether ip belongs to Tailscale's address ranges.
func IsTailscale(ip netip.Addr) bool {
	ip = ip.Unmap()
	return tailscaleV4.Contains(ip) || tailscaleV6.Contains(ip)
}

// IsAllowedPeer reports whether a connection from ip may reach the agent:
// Tailscale addresses, plus loopback for local development and health probes.
func IsAllowedPeer(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || IsTailscale(ip)
}

// PeerIP extracts the IP from a net.Addr such as a *net.TCPAddr.
func PeerIP(addr net.Addr) (netip.Addr, bool) {
	if addr == nil {
		return netip.Addr{}, false
	}
	if tcp, ok := addr.(*net.TCPAddr); ok {
		ip, ok := netip.AddrFromSlice(tcp.IP)
		return ip.Unmap(), ok
	}
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return netip.Addr{}, false
	}
	return ap.Addr().Unmap(), true
}

// ErrNoTailscaleAddr means no local interface currently has a Tailscale IP,
// typically because tailscaled has not come up yet.
var ErrNoTailscaleAddr = errors.New("no Tailscale IPv4 address found on any interface")

// LocalTailscaleIPv4 returns the first Tailscale IPv4 address assigned to a
// local interface.
func LocalTailscaleIPv4() (netip.Addr, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return netip.Addr{}, err
	}
	for _, a := range addrs {
		prefix, err := netip.ParsePrefix(a.String())
		if err != nil {
			continue
		}
		ip := prefix.Addr().Unmap()
		if ip.Is4() && IsTailscale(ip) {
			return ip, nil
		}
	}
	return netip.Addr{}, ErrNoTailscaleAddr
}

// ResolveListen turns a listen setting into a concrete host:port. The host
// "tailscale" is replaced by the local Tailscale IPv4 address.
func ResolveListen(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("invalid listen address %q: %w", listen, err)
	}
	if !strings.EqualFold(host, "tailscale") {
		return listen, nil
	}
	ip, err := LocalTailscaleIPv4()
	if err != nil {
		return "", err
	}
	return net.JoinHostPort(ip.String(), port), nil
}

// CheckBindHost rejects listen hosts that are neither Tailscale nor loopback.
// Wildcard and public addresses are only allowed when explicitly opted in.
func CheckBindHost(hostport string) error {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		return err
	}
	if strings.EqualFold(host, "tailscale") {
		return nil
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("listen host %q must be an IP address or \"tailscale\"", host)
	}
	if !IsAllowedPeer(ip) {
		return fmt.Errorf("listen host %s is not a Tailscale or loopback address (set allow_non_tailscale_bind to override)", ip)
	}
	return nil
}
