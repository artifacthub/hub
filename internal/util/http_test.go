package util

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/tests"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckRestrictions(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		network    string
		address    string
		restricted bool
	}{
		{"public ipv4", "tcp4", "8.8.8.8:443", false},
		{"public ipv6", "tcp6", "[2606:4700:4700::1111]:443", false},
		{"nat64 with public ipv4", "tcp6", "[64:ff9b::808:808]:443", false},
		{"6to4 with public ipv4", "tcp6", "[2002:808:808::]:443", false},
		{"public ipv6 next to teredo", "tcp6", "[2001:4860:4860::8888]:443", false},
		{"public ipv6 next to benchmarking", "tcp6", "[2001:3::1]:443", false},
		{"public ipv6 next to documentation", "tcp6", "[3fff:1000::1]:443", false},
		{"public ipv6 next to srv6", "tcp6", "[5f01::1]:443", false},
		{"public ipv6 next to discard", "tcp6", "[100:0:0:1::1]:443", false},
		{"public ipv4 next to 6to4 relay", "tcp4", "192.88.100.1:443", false},
		{"udp network", "udp4", "8.8.8.8:53", true},
		{"missing port", "tcp4", "8.8.8.8", true},
		{"invalid address", "tcp4", "invalid:443", true},
		{"loopback", "tcp4", "127.0.0.1:80", true},
		{"ipv6 loopback", "tcp6", "[::1]:80", true},
		{"unspecified", "tcp4", "0.0.0.0:80", true},
		{"this network", "tcp4", "0.1.2.3:80", true},
		{"private 10/8", "tcp4", "10.0.0.5:80", true},
		{"private 172.16/12", "tcp4", "172.16.0.1:80", true},
		{"private 192.168/16", "tcp4", "192.168.1.1:80", true},
		{"unique local", "tcp6", "[fd00:ec2::254]:80", true},
		{"link local", "tcp4", "169.254.169.254:80", true},
		{"ipv6 link local with zone", "tcp6", "[fe80::1%eth0]:80", true},
		{"multicast", "tcp4", "224.0.0.1:80", true},
		{"carrier grade nat", "tcp4", "100.64.0.1:80", true},
		{"alibaba metadata", "tcp4", "100.100.100.200:80", true},
		{"azure wire server", "tcp4", "168.63.129.16:80", true},
		{"documentation range", "tcp4", "192.0.2.1:80", true},
		{"benchmarking range", "tcp4", "198.18.0.1:80", true},
		{"reserved range", "tcp4", "240.0.0.1:80", true},
		{"ipv6 documentation range", "tcp6", "[2001:db8::1]:80", true},
		{"ipv4 mapped private", "tcp6", "[::ffff:10.0.0.5]:80", true},
		{"nat64 with private ipv4", "tcp6", "[64:ff9b::a00:5]:80", true},
		{"nat64 with link local ipv4", "tcp6", "[64:ff9b::a9fe:a9fe]:80", true},
		{"nat64 local use", "tcp6", "[64:ff9b:1::a00:5]:80", true},
		{"6to4 with private ipv4", "tcp6", "[2002:a00:5::]:80", true},
		{"6to4 with relay ipv4", "tcp6", "[2002:c058:6301::]:80", true},
		{"ipv4 compatible with link local ipv4", "tcp6", "[::a9fe:a9fe]:80", true},
		{"ipv4 compatible with private ipv4", "tcp6", "[::10.0.0.5]:80", true},
		{"ipv4 compatible with public ipv4", "tcp6", "[::8.8.8.8]:80", true},
		{"ipv4 translated", "tcp6", "[::ffff:0:a9fe:a9fe]:80", true},
		{"site local", "tcp6", "[fec0::1]:80", true},
		{"discard only", "tcp6", "[100::1]:80", true},
		{"teredo", "tcp6", "[2001:0:4136:e378::1]:80", true},
		{"ipv6 benchmarking range", "tcp6", "[2001:2::1]:80", true},
		{"ipv6 second documentation range", "tcp6", "[3fff::1]:80", true},
		{"srv6 sids", "tcp6", "[5f00::1]:80", true},
		{"6to4 relay anycast", "tcp4", "192.88.99.1:80", true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkRestrictions(tc.network, tc.address, nil)
			if tc.restricted {
				assert.ErrorIs(t, err, ErrRestrictedConnection)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestRestrictTransport(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()

	transport := &http.Transport{}
	restrictTransport(transport)
	client := &http.Client{Transport: transport}
	resp, err := client.Get(srv.URL)
	if resp != nil {
		resp.Body.Close()
	}

	require.ErrorIs(t, err, ErrRestrictedConnection)
	assert.Zero(t, hits.Load())
}

func TestRestrictTransportDisablesProxy(t *testing.T) {
	t.Parallel()

	transport := &http.Transport{Proxy: http.ProxyFromEnvironment}
	restrictTransport(transport)

	assert.Nil(t, transport.Proxy)
}

func TestRestrictedHTTPClientDoesNotUseProxy(t *testing.T) {
	t.Parallel()

	client, ok := SetupHTTPClient(true, time.Second).(*http.Client)
	require.True(t, ok)
	transport, ok := client.Transport.(*http.Transport)
	require.True(t, ok)

	assert.Nil(t, transport.Proxy)
}

func TestSetupDefaultTransports(t *testing.T) {
	// Not parallel: these tests update the process-wide default transports
	transports := tests.PreserveDefaultTransports(t)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()

	// Nothing is restricted unless requested
	require.NoError(t, SetupDefaultTransports(false))
	for _, transport := range transports {
		resp, err := (&http.Client{Transport: transport}).Get(srv.URL)
		require.NoError(t, err)
		resp.Body.Close()
	}
	require.EqualValues(t, len(transports), hits.Load())
	hits.Store(0)

	// Both transports are updated in place when restricted
	require.NoError(t, SetupDefaultTransports(true))
	for _, transport := range transports {
		transport.CloseIdleConnections()
		_, err := (&http.Client{Transport: transport}).Get(srv.URL) //nolint:bodyclose
		require.ErrorIs(t, err, ErrRestrictedConnection)
		assert.Nil(t, transport.Proxy)
	}
	assert.Zero(t, hits.Load())

	// The client for operator set destinations is not affected
	resp, err := NewUnrestrictedHTTPClient().Get(srv.URL)
	require.NoError(t, err)
	resp.Body.Close()
	assert.EqualValues(t, 1, hits.Load())
}

func TestCheckRedirect(t *testing.T) {
	t.Parallel()

	type requestReceived struct {
		method        string
		authorization bool
		webhookSecret bool
		referer       string
	}
	type redirection struct {
		location string
		status   int
	}

	// Setup two servers that record the requests received in each path,
	// redirecting them when the path has a redirection set. Both listen on
	// the same host using different ports
	var mu sync.Mutex
	requestsReceived := make(map[string]requestReceived)
	redirections := make(map[string]redirection)
	newServer := func(name string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			requestsReceived[name+r.URL.Path] = requestReceived{
				method:        r.Method,
				authorization: len(r.Header.Values("Authorization")) > 0,
				webhookSecret: len(r.Header.Values(hub.WebhookSecretHeader)) > 0,
				referer:       r.Header.Get("Referer"),
			}
			rd, redirected := redirections[name+r.URL.Path]
			mu.Unlock()
			if redirected {
				w.Header().Set("Location", rd.location)
				w.WriteHeader(rd.status)
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	origin := newServer("origin")
	other := newServer("other")
	redirect := func(key, location string, status int) {
		mu.Lock()
		defer mu.Unlock()
		redirections[key] = redirection{location, status}
	}
	send := func(t *testing.T, method, rawURL string) {
		t.Helper()
		var body io.Reader
		if method == http.MethodPost {
			body = strings.NewReader("payload")
		}
		req, err := http.NewRequest(method, rawURL, body)
		require.NoError(t, err)
		req.SetBasicAuth("user", "pass")
		req.Header.Set(hub.WebhookSecretHeader, "secret")
		resp, err := SetupHTTPClient(false, HTTPClientDefaultTimeout).Do(req)
		require.NoError(t, err)
		resp.Body.Close()
	}
	assertRequest := func(t *testing.T, key, method string, credentials bool, referer string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		received, requested := requestsReceived[key]
		require.True(t, requested, "no request received: %s", key)
		assert.Equal(t, method, received.method, key)
		assert.Equal(t, credentials, received.authorization, key)
		assert.Equal(t, credentials, received.webhookSecret, key)
		assert.Equal(t, referer, received.referer, key)
	}

	t.Run("credentials and referer only kept when redirected to the same origin", func(t *testing.T) {
		testCases := []struct {
			desc             string
			method           string
			status           int
			destination      *httptest.Server
			redirectedMethod string
			kept             bool
		}{
			{"same origin, get", http.MethodGet, http.StatusFound, origin, http.MethodGet, true},
			{"same origin, post", http.MethodPost, http.StatusTemporaryRedirect, origin, http.MethodPost, true},
			{"different origin, get", http.MethodGet, http.StatusFound, other, http.MethodGet, false},
			{"different origin, post (method changed)", http.MethodPost, http.StatusFound, other, http.MethodGet, false},
			{"different origin, post", http.MethodPost, http.StatusTemporaryRedirect, other, http.MethodPost, false},
		}
		for i, tc := range testCases {
			t.Run(tc.desc, func(t *testing.T) {
				destinationName := "origin"
				if tc.destination == other {
					destinationName = "other"
				}
				path := fmt.Sprintf("/single/%d", i)
				startURL := origin.URL + path + "/start?token=secret"
				var expectedReferer string
				if tc.kept {
					expectedReferer = startURL
				}
				redirect("origin"+path+"/start", tc.destination.URL+path+"/end", tc.status)
				send(t, tc.method, startURL)
				assertRequest(t, "origin"+path+"/start", tc.method, true, "")
				assertRequest(t, destinationName+path+"/end", tc.redirectedMethod, tc.kept, expectedReferer)
			})
		}
	})

	t.Run("credentials and referer not sent again when redirected back to the original origin", func(t *testing.T) {
		redirect("origin/back/start", other.URL+"/back/hop", http.StatusFound)
		redirect("other/back/hop", origin.URL+"/back/end", http.StatusFound)
		send(t, http.MethodGet, origin.URL+"/back/start?token=secret")
		assertRequest(t, "origin/back/start", http.MethodGet, true, "")
		assertRequest(t, "other/back/hop", http.MethodGet, false, "")
		assertRequest(t, "origin/back/end", http.MethodGet, false, "")
	})

	t.Run("policy applied by restricted client", func(t *testing.T) {
		client, ok := SetupHTTPClient(true, HTTPClientDefaultTimeout).(*http.Client)
		require.True(t, ok)
		require.NotNil(t, client.CheckRedirect)
		initialReq, err := http.NewRequest(http.MethodGet, "https://repo.url/charts", nil)
		require.NoError(t, err)
		redirectReq, err := http.NewRequest(http.MethodGet, "https://sub.repo.url/charts", nil)
		require.NoError(t, err)
		redirectReq.SetBasicAuth("user", "pass")
		redirectReq.Header.Set(hub.WebhookSecretHeader, "secret")
		redirectReq.Header.Set("Referer", "https://repo.url/charts")

		require.NoError(t, client.CheckRedirect(redirectReq, []*http.Request{initialReq}))
		assert.Empty(t, redirectReq.Header)
	})

	t.Run("headers set using non canonical names are removed", func(t *testing.T) {
		initialReq, err := http.NewRequest(http.MethodGet, "https://repo.url/charts", nil)
		require.NoError(t, err)
		redirectReq, err := http.NewRequest(http.MethodGet, "https://other.url/charts", nil)
		require.NoError(t, err)
		redirectReq.Header["authorization"] = []string{"Basic dXNlcjpwYXNz"}
		redirectReq.Header[hub.WebhookSecretHeader] = []string{"secret"}
		redirectReq.Header["referer"] = []string{"https://repo.url/charts"}
		redirectReq.Header.Set("Content-Type", "application/json")

		require.NoError(t, CheckRedirect(redirectReq, []*http.Request{initialReq}))
		assert.Equal(t, http.Header{"Content-Type": []string{"application/json"}}, redirectReq.Header)
	})

	t.Run("no previous requests", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, origin.URL, nil)
		require.NoError(t, err)
		assert.NoError(t, CheckRedirect(req, nil))
	})

	t.Run("too many redirects", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, origin.URL, nil)
		require.NoError(t, err)
		via := make([]*http.Request, maxRedirects)
		for i := range via {
			via[i] = req
		}
		assert.Error(t, CheckRedirect(req, via))
		assert.NoError(t, CheckRedirect(req, via[:maxRedirects-1]))
	})
}

func TestSameOrigin(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		a        string
		b        string
		expected bool
	}{
		{"https://repo.url/charts", "https://repo.url/charts/pkg1-1.0.0.tgz", true},
		{"https://repo.url/charts", "https://repo.url/other", true},
		{"https://repo.url", "https://repo.url:443/charts", true},
		{"http://repo.url", "http://repo.url:80", true},
		{"https://repo.url", "HTTPS://REPO.URL", true},
		{"oci://registry/namespace/chart", "oci://registry/namespace/chart:1.0.0", true},
		{"oci://registry:5000/namespace/chart", "oci://registry:5000/namespace/chart:1.0.0", true},
		{"https://repo.url", "https://repo.url:", true},
		{"https://repo.url", "https://other.url", false},
		{"https://repo.url", "https://sub.repo.url", false},
		{"https://sub.repo.url", "https://repo.url", false},
		{"https://repo.url", "https://repo.url:8443", false},
		{"https://repo.url", "http://repo.url", false},
		{"https://registry", "oci://registry", false},
		{"oci://registry", "oci://registry:443/namespace/chart", false},
		{"https://repo.url", "/charts/pkg1-1.0.0.tgz", false},
		{"https://repo.url", "//repo.url/charts/pkg1-1.0.0.tgz", false},
		{"https://repo.url", "", false},
		{"/charts", "/charts/pkg1-1.0.0.tgz", false},
		{"//repo.url/charts", "//repo.url/charts/pkg1-1.0.0.tgz", false},
		{"https:///charts", "https:///charts/pkg1-1.0.0.tgz", false},
		{"https://[fe80::1%25eth0]", "https://[fe80::1%25eth0]/charts", true},
		{"https://[fe80::1%25eth0]", "https://[fe80::1%25ETH0]", false},
		{"https://[2001:db8::1]", "https://[2001:DB8::1]:443", true},
		{"https://[::1]", "https://[::2]", false},
		{"", "", false},
		{"oci:registry/a", "oci:registry/b", false},
		{"https://repo\u212a.url", "https://repok.url", false},
	}
	for _, tc := range testCases {
		t.Run(tc.a+" "+tc.b, func(t *testing.T) {
			t.Parallel()
			a, err := url.Parse(tc.a)
			require.NoError(t, err)
			b, err := url.Parse(tc.b)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, SameOrigin(a, b))
			assert.Equal(t, tc.expected, SameOrigin(b, a))
		})
	}

	t.Run("nil urls", func(t *testing.T) {
		t.Parallel()
		u, _ := url.Parse("https://repo.url")
		assert.False(t, SameOrigin(u, nil))
		assert.False(t, SameOrigin(nil, u))
		assert.False(t, SameOrigin(nil, nil))
	})
}
