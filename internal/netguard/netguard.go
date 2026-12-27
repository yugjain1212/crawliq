// Package netguard stops the crawler being used to reach the server's own
// network (SSRF). Anyone who can POST /crawls chooses which URLs we fetch
// and can read the HTML back, so private addresses are refused by default.
package netguard

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// IsPublic reports whether ip is an ordinary internet address.
func IsPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnat.Contains(ip)
}

// Transport returns an HTTP transport that checks the address actually being
// dialled, so redirects and DNS tricks are covered too.
func Transport(allowPrivate bool) *http.Transport {
	d := &net.Dialer{Timeout: 10 * time.Second}
	if !allowPrivate {
		d.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			if !IsPublic(ap.Addr()) {
				return fmt.Errorf("refusing to connect to non-public address %s", ap.Addr())
			}
			return nil
		}
	}
	return &http.Transport{
		DialContext:         d.DialContext,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 10,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
}
