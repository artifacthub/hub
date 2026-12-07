package oci

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/limits"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegistryTransportLimitsMetadata(t *testing.T) {
	t.Parallel()

	const registryURL = "https://registry.example.com"
	digest := "sha256:" + strings.Repeat("a", 64)

	testCases := []struct {
		name       string
		url        string
		redirector string
		limited    bool
	}{
		{"manifest by tag", registryURL + "/v2/ns/repo/manifests/1.0.0", "", true},
		{"manifest by digest", registryURL + "/v2/ns/repo/manifests/" + digest, "", true},
		{"tags", registryURL + "/v2/ns/repo/tags/list", "", true},
		{"tags page", registryURL + "/v2/ns/repo/tags/list?n=100&last=1.0.0", "", true},
		{"referrers", registryURL + "/v2/ns/repo/referrers/" + digest, "", true},
		{"manifest redirected", "https://cdn.example.com/content", registryURL + "/v2/ns/repo/manifests/1.0.0", true},
		{"blob", registryURL + "/v2/ns/repo/blobs/" + digest, "", false},
		{"blob redirected", "https://cdn.example.com/content", registryURL + "/v2/ns/repo/blobs/" + digest, false},
		{"blob of a repository named like a metadata path", registryURL + "/v2/ns/manifests/blobs/" + digest, "", false},
		{"blob of a repository named tags", registryURL + "/v2/tags/list/blobs/" + digest, "", false},
		{"foreign layer", "https://storage.example.com/layers/manifests/layer.tar.gz", "", false},
		{"token", "https://auth.example.com/token?service=registry&scope=repository:ns/repo:pull", "", false},
		{"registry check", registryURL + "/v2/", "", false},
	}

	t.Run("every response is limited when a maximum size is set", func(t *testing.T) {
		t.Parallel()

		for _, tc := range testCases {
			for _, size := range []int{1024, 1025} {
				next := roundTripperFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{},
						Body:       io.NopCloser(bytes.NewReader(make([]byte, size))),
					}, nil
				})
				req := httptest.NewRequest(http.MethodGet, tc.url, nil)

				resp, err := (&registryTransport{next: next, maxResponseSize: 1024}).RoundTrip(req)
				require.NoError(t, err)
				_, err = io.ReadAll(resp.Body)
				require.NoError(t, resp.Body.Close())

				if size > 1024 {
					require.ErrorIs(t, err, limits.ErrContentTooLarge, tc.name)
				} else {
					require.NoError(t, err, tc.name)
				}
			}
		}
	})

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, size := range []int{maxManifestSize, maxManifestSize + 1} {
				next := roundTripperFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{},
						Body:       io.NopCloser(bytes.NewReader(make([]byte, size))),
					}, nil
				})
				req := httptest.NewRequest(http.MethodGet, tc.url, nil)
				if tc.redirector != "" {
					req.Response = &http.Response{Request: httptest.NewRequest(http.MethodGet, tc.redirector, nil)}
				}

				resp, err := (&registryTransport{next: next}).RoundTrip(req)
				require.NoError(t, err)
				data, err := io.ReadAll(resp.Body)
				require.NoError(t, resp.Body.Close())

				if tc.limited && size > maxManifestSize {
					require.ErrorIs(t, err, limits.ErrContentTooLarge)
				} else {
					require.NoError(t, err)
					assert.Len(t, data, size)
				}
			}
		})
	}
}

func TestTagsGetterLimits(t *testing.T) {
	t.Parallel()

	// newTags returns the number of tags requested, which are valid semantic
	// versions built using the major version provided
	newTags := func(major, n int) []string {
		tags := make([]string, 0, n)
		for i := range n {
			tags = append(tags, fmt.Sprintf("%d.%d.0", major, i))
		}
		return tags
	}

	// nextPagePath is the path of the pages of tags after the first one. The
	// registry decides it, and it does not need to look like the path of a
	// list of tags
	const nextPagePath = "/next"

	// newRegistry returns a registry that serves the pages of tags provided,
	// which can be requested as many times as allowed when endless is set
	newRegistry := func(t *testing.T, pages [][]string, endless bool) (*hub.Repository, *atomic.Int64) {
		t.Helper()
		var requests atomic.Int64
		tr := newTestRegistry(t, func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/v2/repo/tags/list" && r.URL.Path != nextPagePath {
				return false
			}
			page := int(requests.Add(1)) - 1
			if page < len(pages)-1 || endless {
				w.Header().Set("Link", fmt.Sprintf(`<%s?page=%d>; rel="next"`, nextPagePath, page+1))
			}
			// Writing the page fails when the client stops reading it for
			// being too large
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "repo",
				"tags": pages[page%len(pages)],
			})
			return true
		})
		return &hub.Repository{URL: hub.RepositoryOCIPrefix + tr.host + "/repo"}, &requests
	}

	t.Run("tags listed from several pages", func(t *testing.T) {
		t.Parallel()

		r, requests := newRegistry(t, [][]string{{"1.0.0", "latest"}, {}, {"1.1.0"}}, false)
		tags, err := NewTagsGetter(nil).Tags(context.Background(), r, true, false)
		require.NoError(t, err)
		assert.Equal(t, []string{"1.1.0", "1.0.0"}, tags)
		assert.Equal(t, int64(3), requests.Load())
	})

	t.Run("as many tags as allowed", func(t *testing.T) {
		t.Parallel()

		r, _ := newRegistry(t, [][]string{newTags(1, maxTags/2), newTags(2, maxTags/2)}, false)
		tags, err := NewTagsGetter(nil).Tags(context.Background(), r, false, false)
		require.NoError(t, err)
		assert.Len(t, tags, maxTags)
	})

	t.Run("too many tags in a page", func(t *testing.T) {
		t.Parallel()

		r, requests := newRegistry(t, [][]string{newTags(1, maxTags+1), newTags(2, 1)}, false)
		tags, err := NewTagsGetter(nil).Tags(context.Background(), r, false, false)
		require.ErrorIs(t, err, ErrTooManyTags)
		assert.Nil(t, tags)
		assert.Equal(t, int64(1), requests.Load())
	})

	t.Run("too many tags in several pages", func(t *testing.T) {
		t.Parallel()

		r, requests := newRegistry(t, [][]string{newTags(1, maxTags/2), newTags(2, maxTags/2), newTags(3, 1), newTags(4, 1)}, false)
		tags, err := NewTagsGetter(nil).Tags(context.Background(), r, false, false)
		require.ErrorIs(t, err, ErrTooManyTags)
		assert.Nil(t, tags)
		assert.Equal(t, int64(3), requests.Load())
	})

	t.Run("too many pages", func(t *testing.T) {
		t.Parallel()

		r, requests := newRegistry(t, [][]string{{}}, true)
		tags, err := NewTagsGetter(nil).Tags(context.Background(), r, false, false)
		require.ErrorIs(t, err, ErrTooManyTags)
		assert.Contains(t, err.Error(), "too many pages")
		assert.Nil(t, tags)
		assert.Equal(t, int64(maxTagsPages), requests.Load())
	})

	t.Run("tag longer than allowed", func(t *testing.T) {
		t.Parallel()

		r, _ := newRegistry(t, [][]string{{"1.0.0", strings.Repeat("a", maxTagLength)}}, false)
		tags, err := NewTagsGetter(nil).Tags(context.Background(), r, false, false)
		require.NoError(t, err)
		assert.Len(t, tags, 2)

		r, _ = newRegistry(t, [][]string{{"1.0.0"}, {strings.Repeat("a", maxTagLength+1)}}, false)
		tags, err = NewTagsGetter(nil).Tags(context.Background(), r, false, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid tag")
		assert.Nil(t, tags)
	})

	t.Run("page larger than allowed", func(t *testing.T) {
		t.Parallel()

		// A few tags with very long names, so that the page does not fit even
		// though the number of tags is within the limit. It applies to all
		// pages, whatever their path is
		longTags := make([]string, 0, 5)
		for i := range 5 {
			longTags = append(longTags, fmt.Sprintf("%d-%s", i, strings.Repeat("a", maxTagsPageSize/4)))
		}
		for _, pages := range [][][]string{{longTags}, {{"1.0.0"}, longTags}} {
			r, _ := newRegistry(t, pages, false)
			tags, err := NewTagsGetter(nil).Tags(context.Background(), r, false, false)
			require.ErrorIs(t, err, limits.ErrContentTooLarge)
			assert.Nil(t, tags)
		}
	})
}
