package repo

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/artifacthub/hub/internal/httpw"
	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/limits"
	"github.com/artifacthub/hub/internal/tests"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHelmIndexLoaderUsesDefaultTransportDialer(t *testing.T) {
	// Not parallel: this test updates the process-wide default transport
	errDial := errors.New("dial error from default transport")
	tests.PreserveDefaultTransports(t)
	http.DefaultTransport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
		return nil, errDial
	}

	l := &HelmIndexLoader{}
	_, _, err := l.LoadIndex(&hub.Repository{Name: "repo1", URL: "http://repo1.example.com"})

	require.Error(t, err)
	assert.Contains(t, err.Error(), errDial.Error())
}

func TestNewHelmTransport(t *testing.T) {
	t.Parallel()

	transport, err := newHelmTransport()

	require.NoError(t, err)
	assert.True(t, transport.DisableCompression)
	assert.NotSame(t, http.DefaultTransport, transport)
}

func TestNewHelmIndexLoader(t *testing.T) {
	t.Parallel()

	t.Run("limit not configured", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t, int64(DefaultMaxHelmIndexSize), NewHelmIndexLoader(nil).maxSize)
		assert.Equal(t, int64(DefaultMaxHelmIndexSize), NewHelmIndexLoader(viper.New()).maxSize)
	})

	t.Run("limit configured", func(t *testing.T) {
		t.Parallel()

		cfg := viper.New()
		cfg.Set(MaxHelmIndexSizeKey, 1024)
		assert.Equal(t, int64(1024), NewHelmIndexLoader(cfg).maxSize)
	})
}

func TestHelmIndexLoaderLoadIndex(t *testing.T) {
	t.Parallel()

	index := []byte("apiVersion: v1\nentries: {}\n")
	newServer := func(t *testing.T, status int) *httptest.Server {
		t.Helper()
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/charts/index.yaml", r.URL.Path)
			assert.Equal(t, httpw.UserAgent, r.Header.Get("User-Agent"))
			assert.Empty(t, r.Header.Get("Accept-Encoding"))
			w.WriteHeader(status)
			_, _ = w.Write(index)
		}))
		t.Cleanup(ts.Close)
		return ts
	}

	t.Run("index file loaded", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name   string
			loader *HelmIndexLoader
		}{
			{"default limit", &HelmIndexLoader{}},
			{"index file as large as the limit", &HelmIndexLoader{maxSize: int64(len(index))}},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				ts := newServer(t, http.StatusOK)
				indexFile, digest, err := tc.loader.LoadIndex(&hub.Repository{Name: "repo1", URL: ts.URL + "/charts"})
				require.NoError(t, err)
				assert.Equal(t, "v1", indexFile.APIVersion)
				assert.Equal(t, getDigest(index), digest)
			})
		}
	})

	t.Run("credentials sent when available", func(t *testing.T) {
		t.Parallel()

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			username, password, ok := r.BasicAuth()
			assert.True(t, ok)
			assert.Equal(t, "user", username)
			assert.Equal(t, "pass", password)
			_, _ = w.Write(index)
		}))
		t.Cleanup(ts.Close)

		l := &HelmIndexLoader{}
		_, _, err := l.LoadIndex(&hub.Repository{Name: "repo1", URL: ts.URL, AuthUser: "user", AuthPass: "pass"})
		require.NoError(t, err)
	})

	t.Run("credentials not sent when redirected to a different origin", func(t *testing.T) {
		t.Parallel()

		// Both servers listen on the same host using different ports
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _, ok := r.BasicAuth()
			assert.False(t, ok)
			_, _ = w.Write(index)
		}))
		t.Cleanup(other.Close)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _, ok := r.BasicAuth()
			assert.True(t, ok)
			http.Redirect(w, r, other.URL+"/index.yaml", http.StatusFound)
		}))
		t.Cleanup(ts.Close)

		l := &HelmIndexLoader{}
		_, _, err := l.LoadIndex(&hub.Repository{Name: "repo1", URL: ts.URL, AuthUser: "user", AuthPass: "pass"})
		require.NoError(t, err)
	})

	t.Run("credentials not sent when incomplete", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name     string
			authUser string
			authPass string
		}{
			{"no credentials", "", ""},
			{"only user", "user", ""},
			{"only password", "", "pass"},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					assert.Empty(t, r.Header.Get("Authorization"))
					_, _ = w.Write(index)
				}))
				t.Cleanup(ts.Close)

				l := &HelmIndexLoader{}
				_, _, err := l.LoadIndex(&hub.Repository{
					Name:     "repo1",
					URL:      ts.URL,
					AuthUser: tc.authUser,
					AuthPass: tc.authPass,
				})
				require.NoError(t, err)
			})
		}
	})

	t.Run("index file larger than the limit", func(t *testing.T) {
		t.Parallel()

		ts := newServer(t, http.StatusOK)
		l := &HelmIndexLoader{maxSize: int64(len(index)) - 1}
		indexFile, digest, err := l.LoadIndex(&hub.Repository{Name: "repo1", URL: ts.URL + "/charts"})
		require.ErrorIs(t, err, limits.ErrContentTooLarge)
		assert.Nil(t, indexFile)
		assert.Empty(t, digest)
	})

	t.Run("unexpected status code received", func(t *testing.T) {
		t.Parallel()

		ts := newServer(t, http.StatusNotFound)
		l := &HelmIndexLoader{}
		_, _, err := l.LoadIndex(&hub.Repository{Name: "repo1", URL: ts.URL + "/charts"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to fetch")
		assert.Contains(t, err.Error(), "404")
	})

	t.Run("null and metadata-less entries are filtered before sorting", func(t *testing.T) {
		t.Parallel()

		indexWithNulls := []byte(`apiVersion: v1
entries:
  chart1:
    - null
    - name: chart1
      version: 1.0.0
      urls:
        - https://example.com/chart1-1.0.0.tgz
    - urls:
        - https://example.com/chart1-no-metadata.tgz
    - name: chart1
      version: 2.0.0
      urls:
        - https://example.com/chart1-2.0.0.tgz
  only-null:
    - null
`)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(indexWithNulls)
		}))
		t.Cleanup(ts.Close)

		l := &HelmIndexLoader{}
		indexFile, _, err := l.LoadIndex(&hub.Repository{Name: "repo1", URL: ts.URL})
		require.NoError(t, err)
		require.Len(t, indexFile.Entries["chart1"], 2)
		assert.Equal(t, "2.0.0", indexFile.Entries["chart1"][0].Version)
		assert.Equal(t, "1.0.0", indexFile.Entries["chart1"][1].Version)
		assert.NotContains(t, indexFile.Entries, "only-null")
	})
}
