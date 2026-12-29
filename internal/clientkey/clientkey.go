// Package clientkey groups client addresses the way abuse limits count them.
package clientkey

import "net/netip"

// Of returns the key of a client address: the address itself for IPv4, and
// its /64 for IPv6, the block a single subscriber usually gets, so rotating
// addresses inside it does not escape a limit. Anything that is not an IP
// address is returned as it is.
func Of(ip string) string { return OfPrefix(ip, 64) }

// OfPrefix is Of with the IPv6 block of the given number of bits in place of
// the /64.
func OfPrefix(ip string, bits int) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || a.Unmap().Is4() {
		return ip
	}
	p, err := a.WithZone("").Prefix(bits)
	if err != nil {
		return ip
	}
	return p.String()
}
