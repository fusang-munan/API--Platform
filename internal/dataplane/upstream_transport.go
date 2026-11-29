package dataplane

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

var errUpstreamAddress = errors.New("upstream address is not publicly routable")

var nonPublicUpstreamNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("fec0::/10"),
}

func publicUpstreamAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.Zone() != "" {
		return false
	}
	for _, network := range nonPublicUpstreamNetworks {
		if network.Contains(addr) {
			return false
		}
	}
	return true
}

// Resolve once and dial vetted IP addresses. TLS verification and HTTP Host
// still use the provider hostname.
func dialPublicUpstream(ctx context.Context, network, address string, resolver *net.Resolver, dialer *net.Dialer) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	dialErr := errUpstreamAddress
	for _, ip := range ips {
		if publicUpstreamAddress(ip) {
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return conn, nil
			}
			dialErr = err
		}
	}
	return nil, dialErr
}

func stopUpstreamRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

var errUpstreamBodyIdle = errors.New("upstream response body became idle")

type upstreamIdleBody struct {
	body    io.ReadCloser
	timeout time.Duration
	cancel  context.CancelFunc
	once    sync.Once
	err     error
}

func (b *upstreamIdleBody) Read(p []byte) (int, error) {
	timer := time.AfterFunc(b.timeout, func() {
		b.cancel()
		_ = b.Close()
	})
	n, err := b.body.Read(p)
	if !timer.Stop() {
		return n, errUpstreamBodyIdle
	}
	return n, err
}

func (b *upstreamIdleBody) Close() error {
	b.once.Do(func() { b.err = b.body.Close() })
	return b.err
}
