package handlers

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/artifacthub/hub/internal/handlers/user"
	"github.com/artifacthub/hub/internal/pkg"
	"github.com/rs/zerolog"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	zerolog.SetGlobalLevel(zerolog.Disabled)
	os.Exit(m.Run())
}

func TestRealIP(t *testing.T) {
	checkRemoteAddr := func(expectedRemoteAddr, expectedHost string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, expectedRemoteAddr, r.RemoteAddr)
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			assert.NoError(t, err)
			assert.Equal(t, expectedHost, host)
		}
	}

	testCases := []struct {
		xForwardedFor      string
		xffIndex           int
		expectedRemoteAddr string
		expectedHost       string
	}{
		{
			"",
			0,
			"1.1.1.1:",
			"1.1.1.1",
		},
		{
			"",
			1,
			"1.1.1.1:",
			"1.1.1.1",
		},
		{
			"2.2.2.2",
			0,
			"2.2.2.2:",
			"2.2.2.2",
		},
		{
			"2.2.2.2",
			1,
			"1.1.1.1:",
			"1.1.1.1",
		},
		{
			"2.2.2.2",
			5,
			"1.1.1.1:",
			"1.1.1.1",
		},
		{
			"2.2.2.2",
			-1,
			"2.2.2.2:",
			"2.2.2.2",
		},
		{
			"2.2.2.2",
			-5,
			"1.1.1.1:",
			"1.1.1.1",
		},
		{
			"2.2.2.2, 3.3.3.3",
			-1,
			"3.3.3.3:",
			"3.3.3.3",
		},
		{
			"2.2.2.2, 3.3.3.3",
			-2,
			"2.2.2.2:",
			"2.2.2.2",
		},
		{
			"2.2.2.2, 3.3.3.3",
			1,
			"3.3.3.3:",
			"3.3.3.3",
		},
		{
			"2.2.2.2, 3.3.3.3",
			2,
			"1.1.1.1:",
			"1.1.1.1",
		},
		{
			"  2.2.2.2, 3.3.3.3,  4.4.4.4",
			0,
			"2.2.2.2:",
			"2.2.2.2",
		},
		{
			"2.2.2.2, 3.3.3.3,  4.4.4.4",
			-1,
			"4.4.4.4:",
			"4.4.4.4",
		},
		{
			"2.2.2.2, 3.3.3.3,  4.4.4.4",
			-2,
			"3.3.3.3:",
			"3.3.3.3",
		},
		{
			"2001:db8::1",
			0,
			"[2001:db8::1]:",
			"2001:db8::1",
		},
		{
			"[2001:db8::1]:44321",
			0,
			"[2001:db8::1]:",
			"2001:db8::1",
		},
		{
			"2.2.2.2:12345",
			0,
			"2.2.2.2:",
			"2.2.2.2",
		},
		{
			"2001:db8::1, 198.51.100.2, 2001:db8::2",
			-2,
			"198.51.100.2:",
			"198.51.100.2",
		},
		{
			"198.51.100.1, 2001:db8:abcd::42, 198.51.100.99",
			-2,
			"[2001:db8:abcd::42]:",
			"2001:db8:abcd::42",
		},
		{
			"2001:db8::1, [2001:db8::2]:8080",
			-1,
			"[2001:db8::2]:",
			"2001:db8::2",
		},
	}
	for _, tc := range testCases {
		desc := fmt.Sprintf("XFF: %s Index: %d", tc.xForwardedFor, tc.xffIndex)
		t.Run(desc, func(t *testing.T) {
			t.Parallel()
			w := httptest.NewRecorder()
			r := &http.Request{
				RemoteAddr: "1.1.1.1:",
				Header: http.Header{
					xForwardedFor: []string{tc.xForwardedFor},
				},
			}
			realIP(tc.xffIndex)(checkRemoteAddr(tc.expectedRemoteAddr, tc.expectedHost)).ServeHTTP(w, r)
		})
	}
}

func setupTestRouter(t *testing.T, webBuildPath string) (*Handlers, *pkg.ManagerMock, *pkg.ViewsTrackerMock) {
	t.Helper()
	if webBuildPath == "" {
		webBuildPath = t.TempDir()
	}
	indexPath := filepath.Join(webBuildPath, "index.html")
	if _, err := os.Stat(indexPath); os.IsNotExist(err) {
		require.NoError(t, os.WriteFile(indexPath, []byte("<!doctype html><html><head></head><body></body></html>"), 0o600))
	}

	cfg := viper.New()
	cfg.Set("server.baseURL", "https://artifacthub.io")
	cfg.Set("server.cookie.hashKey", "01234567890123456789012345678901")
	cfg.Set("server.csrf.authKey", "01234567890123456789012345678901")
	cfg.Set("server.csrf.secure", false)
	cfg.Set("server.xffIndex", -2)
	cfg.Set("server.webBuildPath", webBuildPath)

	pm := &pkg.ManagerMock{}
	vt := &pkg.ViewsTrackerMock{}
	h, err := Setup(context.Background(), cfg, &Services{
		PackageManager: pm,
		ViewsTracker:   vt,
	})
	require.NoError(t, err)
	return h, pm, vt
}

func fetchCSRF(t *testing.T, router http.Handler) (string, []*http.Cookie) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "https://artifacthub.io/api/v1/csrf", nil)
	req.Host = "artifacthub.io"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	resp := w.Result()
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	token := resp.Header.Get(csrfHeader)
	require.NotEmpty(t, token)
	return token, resp.Cookies()
}

func TestTrackViewRouter(t *testing.T) {
	packageID := "00000000-0000-0000-0000-000000000001"

	t.Run("rejects request missing CSRF token", func(t *testing.T) {
		h, _, vt := setupTestRouter(t, "")
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("https://artifacthub.io/api/v1/packages/%s/1.0.0/views", packageID), nil)
		req.Host = "artifacthub.io"
		req.Header.Set("Origin", "https://artifacthub.io")
		req.RemoteAddr = "198.51.100.1:1234"
		w := httptest.NewRecorder()
		h.Router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusForbidden, w.Result().StatusCode)
		vt.AssertExpectations(t)
	})

	t.Run("rejects cross-origin Origin header via CSRF middleware", func(t *testing.T) {
		h, _, vt := setupTestRouter(t, "")
		token, cookies := fetchCSRF(t, h.Router)

		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("https://artifacthub.io/api/v1/packages/%s/1.0.0/views", packageID), nil)
		req.Host = "artifacthub.io"
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set(csrfHeader, token)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.Router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusForbidden, w.Result().StatusCode)
		vt.AssertExpectations(t)
	})

	t.Run("rejects API key headers (both and partial) closing CSRF bypass", func(t *testing.T) {
		h, _, vt := setupTestRouter(t, "")
		token, cookies := fetchCSRF(t, h.Router)

		cases := []struct {
			name      string
			keyID     string
			keySecret string
			withCSRF  bool
		}{
			{"both headers without CSRF", "id", "secret", false},
			{"both headers with CSRF", "id", "secret", true},
			{"only X-API-KEY-ID with CSRF", "id", "", true},
			{"only X-API-KEY-SECRET with CSRF", "", "secret", true},
			{"only X-API-KEY-ID without CSRF", "id", "", false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("https://artifacthub.io/api/v1/packages/%s/1.0.0/views", packageID), nil)
				req.Host = "artifacthub.io"
				req.Header.Set("Origin", "https://artifacthub.io")
				req.RemoteAddr = "198.51.100.2:1234"
				if tc.keyID != "" {
					req.Header.Set(user.APIKeyIDHeader, tc.keyID)
				}
				if tc.keySecret != "" {
					req.Header.Set(user.APIKeySecretHeader, tc.keySecret)
				}
				if tc.withCSRF {
					req.Header.Set(csrfHeader, token)
					for _, c := range cookies {
						req.AddCookie(c)
					}
				}
				w := httptest.NewRecorder()
				h.Router.ServeHTTP(w, req)

				assert.Equal(t, http.StatusForbidden, w.Result().StatusCode)
				if tc.withCSRF || (tc.keyID != "" && tc.keySecret != "") {
					assert.Equal(t, "no-store", w.Result().Header.Get("Cache-Control"))
				}
			})
		}
		vt.AssertExpectations(t)
	})

	t.Run("valid CSRF browser request tracks view and sets no-store", func(t *testing.T) {
		h, _, vt := setupTestRouter(t, "")
		token, cookies := fetchCSRF(t, h.Router)
		vt.On("TrackView", packageID, "1.0.0+build.1").Return(nil).Once()
		vt.On("TrackView", packageID, "1.0.0+build.2").Return(nil).Once()
		vt.On("TrackView", packageID, "1.0.0%tag").Return(nil).Once()
		vt.On("TrackView", packageID, "1.0.0+build%tag").Return(nil).Once()

		for _, rawPathVersion := range []string{"1.0.0%2Bbuild.1", "1.0.0+build.2", "1.0.0%25tag", "1.0.0%2Bbuild%25tag"} {
			req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("https://artifacthub.io/api/v1/packages/%s/%s/views", packageID, rawPathVersion), nil)
			req.Host = "artifacthub.io"
			req.Header.Set("Origin", "https://artifacthub.io")
			req.RemoteAddr = "10.0.0.1:1234"
			req.Header.Set("X-Forwarded-For", "2001:db8:1234::1, 198.51.100.50")
			req.Header.Set("User-Agent", "Mozilla/5.0 Chrome/120.0")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set(csrfHeader, token)
			for _, c := range cookies {
				req.AddCookie(c)
			}
			w := httptest.NewRecorder()
			h.Router.ServeHTTP(w, req)

			assert.Equal(t, http.StatusNoContent, w.Result().StatusCode)
			assert.Equal(t, "no-store", w.Result().Header.Get("Cache-Control"))
		}

		// Percent-encoded NUL byte must be rejected with 400
		badReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("https://artifacthub.io/api/v1/packages/%s/1.0.0%%00bad/views", packageID), nil)
		badReq.Host = "artifacthub.io"
		badReq.Header.Set("Origin", "https://artifacthub.io")
		badReq.RemoteAddr = "10.0.0.1:1234"
		badReq.Header.Set("X-Forwarded-For", "2001:db8:1234::1, 198.51.100.50")
		badReq.Header.Set("User-Agent", "Mozilla/5.0 Chrome/120.0")
		badReq.Header.Set(csrfHeader, token)
		for _, c := range cookies {
			badReq.AddCookie(c)
		}
		badW := httptest.NewRecorder()
		h.Router.ServeHTTP(badW, badReq)
		assert.Equal(t, http.StatusBadRequest, badW.Result().StatusCode)
		assert.Equal(t, "no-store", badW.Result().Header.Get("Cache-Control"))

		vt.AssertExpectations(t)
	})

	t.Run("Sec-Fetch-Site cross-site is silently dropped", func(t *testing.T) {
		h, _, vt := setupTestRouter(t, "")
		token, cookies := fetchCSRF(t, h.Router)

		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("https://artifacthub.io/api/v1/packages/%s/1.0.0/views", packageID), nil)
		req.Host = "artifacthub.io"
		req.Header.Set("Origin", "https://artifacthub.io")
		req.RemoteAddr = "198.51.100.10:1234"
		req.Header.Set("User-Agent", "Mozilla/5.0 Chrome/120.0")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set(csrfHeader, token)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.Router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNoContent, w.Result().StatusCode)
		assert.Equal(t, "no-store", w.Result().Header.Get("Cache-Control"))
		vt.AssertExpectations(t)
	})

	t.Run("GET views remains unchanged with 1h cache", func(t *testing.T) {
		h, pm, _ := setupTestRouter(t, "")
		pm.On("GetViewsJSON", mock.Anything, packageID).Return([]byte(`{"1.0.0":{"2026-12-03":5}}`), nil).Once()

		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("http://artifacthub.io/api/v1/packages/%s/views", packageID), nil)
		req.Host = "artifacthub.io"
		w := httptest.NewRecorder()
		h.Router.ServeHTTP(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "max-age=3600", resp.Header.Get("Cache-Control"))
		pm.AssertExpectations(t)
	})
}

func TestRobotsTxtRouter(t *testing.T) {
	t.Run("serves fallback robots.txt on GET and HEAD", func(t *testing.T) {
		h, _, _ := setupTestRouter(t, "")

		for _, method := range []string{http.MethodGet, http.MethodHead} {
			req := httptest.NewRequest(method, "http://artifacthub.io/robots.txt", nil)
			w := httptest.NewRecorder()
			h.Router.ServeHTTP(w, req)

			resp := w.Result()
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			require.NoError(t, err)

			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, "text/plain; charset=utf-8", resp.Header.Get("Content-Type"))
			assert.Equal(t, "max-age=600", resp.Header.Get("Cache-Control"))
			if method == http.MethodGet {
				assert.Contains(t, string(body), "User-agent: *")
				assert.Contains(t, string(body), "Disallow: /api/v1/packages/*/*/views$")
			} else {
				assert.Empty(t, body)
			}
		}
	})

	t.Run("serves robots.txt from webBuildPath when present", func(t *testing.T) {
		tmpDir := t.TempDir()
		customContent := "User-agent: *\nDisallow: /api/v1/packages/*/*/views$\n"
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "robots.txt"), []byte(customContent), 0o600))

		h, _, _ := setupTestRouter(t, tmpDir)
		req := httptest.NewRequest(http.MethodGet, "http://artifacthub.io/robots.txt", nil)
		w := httptest.NewRecorder()
		h.Router.ServeHTTP(w, req)

		resp := w.Result()
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.NoError(t, err)

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "text/plain; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Equal(t, "max-age=600", resp.Header.Get("Cache-Control"))
		assert.Equal(t, customContent, string(body))
	})
}
