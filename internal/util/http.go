package util

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/artifacthub/hub/internal/hub"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// HTTPClientDefaultTimeout represents the default timeout used for http
// clients.
const HTTPClientDefaultTimeout = 10 * time.Second

// maxRedirects is the maximum number of redirects followed by the http clients
// using CheckRedirect. It matches the limit applied by default by the standard
// library.
const maxRedirects = 10

// defaultDialTimeout and defaultDialKeepAlive match the dialer settings of the
// process-wide default transports.
const (
	defaultDialKeepAlive = 30 * time.Second
	defaultDialTimeout   = 30 * time.Second
)

var (
	// ErrRestrictedConnection error indicates that connections to the provided
	// address are restricted.
	ErrRestrictedConnection = errors.New("restricted connection")

	// nat64Prefix is the NAT64 well-known prefix, which embeds an IPv4 address
	// in its last four bytes.
	nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")

	// restrictedPrefixes contains the special purpose ranges that are not
	// covered by the checks available in the netip package.
	restrictedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("168.63.129.16/32"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("192.88.99.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("::/96"),
		netip.MustParsePrefix("::ffff:0:0:0/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("2001:2::/48"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("3fff::/20"),
		netip.MustParsePrefix("5f00::/16"),
		netip.MustParsePrefix("fec0::/10"),
	}

	// sixToFourPrefix is the 6to4 prefix, which embeds an IPv4 address right
	// after its first two bytes.
	sixToFourPrefix = netip.MustParsePrefix("2002::/16")
)

// NewUnrestrictedHTTPClient returns an http client that does not depend on the
// process-wide default transports, so it is not affected by the restrictions
// applied by SetupDefaultTransports. It must only be used to reach destinations
// that are not user-controlled, like the configured OIDC issuer or the GitHub
// and Google OAuth endpoints.
func NewUnrestrictedHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				KeepAlive: defaultDialKeepAlive,
				Timeout:   defaultDialTimeout,
			}).DialContext,
			ExpectContinueTimeout: 1 * time.Second,
			ForceAttemptHTTP2:     true,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConns:          100,
			Proxy:                 http.ProxyFromEnvironment,
			TLSHandshakeTimeout:   HTTPClientDefaultTimeout,
		},
	}
}

// SetupDefaultTransports applies the address restrictions to the process-wide
// default transports when restricted is set to true, covering the libraries
// that do not use the clients returned by SetupHTTPClient, like the OCI registry
// clients. The transports are updated in place because some libraries keep a
// reference to them, so this function must be called before any request is made.
func SetupDefaultTransports(restricted bool) error {
	if !restricted {
		return nil
	}
	for _, rt := range []http.RoundTripper{http.DefaultTransport, remote.DefaultTransport} {
		transport, ok := rt.(*http.Transport)
		if !ok {
			return fmt.Errorf("unsupported default transport type: %T", rt)
		}
		restrictTransport(transport)
	}
	return nil
}

// SetupHTTPClient is a helper that returns an http client. If restricted is
// set to true, the http client won't be able to make requests to a set of
// restricted addresses. The client uses CheckRedirect as its redirect policy,
// which requests carrying repository credentials or webhook secrets rely on.
func SetupHTTPClient(restricted bool, timeout time.Duration) hub.HTTPClient {
	if restricted {
		return setupRestrictedHTTPClient(timeout)
	}
	return &http.Client{
		CheckRedirect: CheckRedirect,
		Timeout:       timeout,
	}
}

// setupRestrictedHTTPClient returns an http client that is not allowed to make
// requests to a set of restricted addresses. It does not use proxies for the
// reasons explained in restrictTransport.
func setupRestrictedHTTPClient(timeout time.Duration) hub.HTTPClient {
	dialer := &net.Dialer{
		Timeout: timeout,
		Control: checkRestrictions,
	}
	transport := &http.Transport{
		DialContext: dialer.DialContext,
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return tls.DialWithDialer(dialer, network, addr, &tls.Config{
				MinVersion: tls.VersionTLS12,
			})
		},
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          100,
		TLSHandshakeTimeout:   timeout,
	}
	return &http.Client{
		CheckRedirect: CheckRedirect,
		Timeout:       timeout,
		Transport:     transport,
	}
}

// CheckRedirect is a redirect policy for http clients that removes the headers
// that may expose credentials once a redirect leaves the origin of the
// original request, so that they are not sent to a location they were not
// provided for. These are the headers removed, which the standard library
// would send otherwise:
//
//   - Authorization: kept when redirecting to the same host or any of its
//     subdomains, regardless of the scheme and port used.
//   - The header used for webhook secrets: custom headers are always kept.
//   - Referer: set to the url of the previous request, which may contain a
//     token (as webhook urls often do), unless redirecting from https to http.
func CheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 {
		return nil
	}
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	leftOrigin := func(r *http.Request) bool {
		return !SameOrigin(via[0].URL, r.URL)
	}
	if leftOrigin(req) || slices.ContainsFunc(via, leftOrigin) {
		// Names are compared in their canonical form, as headers may have
		// been set directly in the map using a different one
		for name := range req.Header {
			switch http.CanonicalHeaderKey(name) {
			case "Authorization", "Referer", http.CanonicalHeaderKey(hub.WebhookSecretHeader):
				delete(req.Header, name)
			}
		}
	}
	return nil
}

// SameOrigin checks if the urls provided have the same scheme, host and port.
// Urls that do not have a scheme or a host do not have an origin, so they are
// never considered to be in the same one.
func SameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil || a.Scheme == "" || a.Hostname() == "" {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		sameHostname(a.Hostname(), b.Hostname()) &&
		effectivePort(a) == effectivePort(b)
}

// sameHostname checks if the hostnames provided are the same one. The
// comparison is only case insensitive for hostnames made of ascii characters,
// as the case mapping of other ones may not match the one applied when the
// name is resolved. IPv6 zones are case sensitive as well.
func sameHostname(a, b string) bool {
	if a == b {
		return true
	}
	isASCIIName := func(hostname string) bool {
		for i := 0; i < len(hostname); i++ {
			if hostname[i] >= utf8.RuneSelf || hostname[i] == '%' {
				return false
			}
		}
		return true
	}
	return isASCIIName(a) && isASCIIName(b) && strings.EqualFold(a, b)
}

// effectivePort returns the port of the url provided, falling back to the
// default one for its scheme when it is not set. Only http and https have a
// default port: other schemes, like oci, must use the same explicit port (or
// none) to be considered to be in the same origin.
func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

// restrictTransport makes the transport provided check the restrictions on
// every connection, preserving the rest of its configuration. Proxies are not
// used, as the restrictions would only apply to the address of the proxy, not to
// the final destination.
func restrictTransport(transport *http.Transport) {
	transport.Proxy = nil
	transport.DialContext = (&net.Dialer{
		Control:   checkRestrictions,
		KeepAlive: defaultDialKeepAlive,
		Timeout:   defaultDialTimeout,
	}).DialContext
}

// checkRestrictions checks if a connection to the provided network and address
// should be restricted.
func checkRestrictions(network string, address string, conn syscall.RawConn) error {
	if network != "tcp4" && network != "tcp6" {
		return ErrRestrictedConnection
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrRestrictedConnection
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return ErrRestrictedConnection
	}
	if isRestrictedAddr(addr) {
		return ErrRestrictedConnection
	}
	return nil
}

// isRestrictedAddr checks if the address provided is restricted. IPv6 addresses
// embedding an IPv4 one are restricted based on the embedded address, as they
// can be used to reach it. Deprecated forms of those addresses, like the IPv4
// compatible ones, are always restricted.
func isRestrictedAddr(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return true
	}
	for _, prefix := range restrictedPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	bytes := addr.As16()
	switch {
	case nat64Prefix.Contains(addr):
		return isRestrictedAddr(netip.AddrFrom4([4]byte(bytes[12:16])))
	case sixToFourPrefix.Contains(addr):
		return isRestrictedAddr(netip.AddrFrom4([4]byte(bytes[2:6])))
	}
	return false
}
