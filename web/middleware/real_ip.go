package middleware

import (
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/internal/requeststate"
)

// RealIPOptions identifies trusted connecting proxies and their client-IP headers.
type RealIPOptions struct {
	// TrustedProxies contains CIDRs; an empty list trusts no forwarded headers.
	TrustedProxies []string
	// IPHeaders is tried in order, defaulting to X-Forwarded-For then X-Real-IP.
	// X-Forwarded-For supports comma-separated chains; other headers hold one IP.
	IPHeaders []string
}

// RealIP resolves full client addresses only when the socket peer is trusted.
// It walks forwarded chains from nearest to farthest, stopping at the first
// untrusted hop. Malformed input falls back to the socket peer. RemoteAddr is
// preserved. Mount before routing so all request logs observe the resolved address.
func RealIP(options RealIPOptions) (web.Middleware, error) {
	prefixes := make([]netip.Prefix, 0, len(options.TrustedProxies))
	for _, value := range options.TrustedProxies {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid proxy CIDR %q", ErrInvalidOptions, value)
		}
		if prefix.Addr().Is4In6() {
			if prefix.Bits() < 96 {
				return nil, fmt.Errorf("%w: mapped IPv4 proxy CIDR must have at least 96 prefix bits", ErrInvalidOptions)
			}
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	headers := append([]string(nil), options.IPHeaders...)
	if len(headers) == 0 {
		headers = []string{"X-Forwarded-For", "X-Real-IP"}
	}
	for i, header := range headers {
		if strings.TrimSpace(header) == "" {
			return nil, fmt.Errorf("%w: IP header cannot be empty", ErrInvalidOptions)
		}
		headers[i] = http.CanonicalHeaderKey(header)
	}
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			peer := requeststate.PeerIP(c.Request.RemoteAddr)
			client := forwardedIP(c.Request, peer, prefixes, headers)
			if state := requeststate.FromContext(c.Request.Context()); state != nil {
				state.SetIP(client)
			}
			return next(c)
		}
	}, nil
}

// trusted reports whether a parsed address falls within a configured proxy network.
func trusted(ip netip.Addr, prefixes []netip.Prefix) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

// forwardedIP validates a configured header and traverses only trusted proxy hops.
func forwardedIP(r *http.Request, peer netip.Addr, prefixes []netip.Prefix, headers []string) netip.Addr {
	if !trusted(peer, prefixes) {
		return peer
	}
	for _, header := range headers {
		value := strings.Join(r.Header.Values(header), ",")
		if value == "" {
			continue
		}
		parts := strings.Split(value, ",")
		if header != "X-Forwarded-For" && len(parts) != 1 {
			return peer
		}
		chain := make([]netip.Addr, len(parts))
		for i, part := range parts {
			ip, err := netip.ParseAddr(strings.TrimSpace(part))
			if err != nil || ip.Zone() != "" {
				return peer
			}
			chain[i] = ip.Unmap()
		}
		client := peer
		for i := len(chain) - 1; i >= 0 && trusted(client, prefixes); i-- {
			client = chain[i]
		}
		return client
	}
	return peer
}
