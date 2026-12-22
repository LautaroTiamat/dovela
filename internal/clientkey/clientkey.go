// Package clientkey groups client addresses the way abuse limits count them.
package clientkey

import "net/netip"

// Of returns the key of a client address: the address itself for IPv4, and
// its /64 for IPv6, the block a single subscriber usually gets, so rotating
// addresses inside it does not escape a limit. Anything that is not an IP
// address is returned as it is.
func Of(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || a.Unmap().Is4() {
		return ip
	}
	p, err := a.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}
