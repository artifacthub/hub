package container

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/artifacthub/hub/internal/httpw"
	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/limits"
	"github.com/artifacthub/hub/internal/tests"
	"github.com/artifacthub/hub/internal/tracker/source"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestTrackerSourceIgnoredPackages(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		desc                   string
		tags                   []hub.ContainerImageTag
		expectRegistryRequests bool
	}{
		{
			"ignored tags skipped, tag not ignored fetched",
			[]hub.ContainerImageTag{
				{Name: "1.0.0", Mutable: true},
				{Name: "2.0.0", Mutable: false},
				{Name: "3.0.0", Mutable: false},
				{Name: "v4.0.0", Mutable: true},
			},
			true,
		},
		{
			"all tags to process ignored",
			[]hub.ContainerImageTag{
				{Name: "1.0.0", Mutable: true},
				{Name: "2.0.0", Mutable: false},
				{Name: "3.0.0", Mutable: false},
			},
			false,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			// Setup fake registry
			var requests atomic.Int64
			registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusNotFound)
			}))
			defer registry.Close()
			host := strings.TrimPrefix(registry.URL, "http://")

			// Setup services and expectations
			sw := source.NewTestsServicesWrapper()
			sw.Ec.Test(t)
			sw.Hc.Test(t)
			sw.Op.Test(t)
			sw.Is.Test(t)
			sw.Sc.Test(t)
			var logs bytes.Buffer
			sw.Svc.Logger = zerolog.New(zerolog.SyncWriter(&logs))
			data, err := json.Marshal(hub.ContainerImageData{Tags: tc.tags})
			require.NoError(t, err)
			i := &hub.TrackerSourceInput{
				Repository: &hub.Repository{
					RepositoryID: "repo1",
					URL:          hub.RepositoryOCIPrefix + host + "/ns/img",
					Data:         data,
				},
				RepositoryMetadata: &hub.RepositoryMetadata{
					Ignore: []*hub.RepositoryIgnoreEntry{
						{
							Name: "img",
							// 4 matches a normalized 4.0.0, but not the raw v4.0.0 tag
							Version: `^[124]\.0\.0$`,
						},
					},
				},
				PackagesRegistered: map[string]string{
					"img@2.0.0": "digest2",
					"img@3.0.0": "digest3",
				},
				Svc: sw.Svc,
			}
			if tc.expectRegistryRequests {
				sw.Ec.On("Append", "repo1", mock.Anything).Return().Once()
			}

			// Run test and check expectations
			packages, err := NewTrackerSource(i).GetPackagesAvailable()
			require.NoError(t, err)
			assert.Equal(t, map[string]*hub.Package{
				"img@3.0.0": {
					Name:    "img",
					Version: "3.0.0",
					Digest:  hub.HasNotChanged,
				},
			}, packages)
			if tc.expectRegistryRequests {
				assert.Positive(t, requests.Load())
			} else {
				assert.Zero(t, requests.Load())
			}
			assert.NotContains(t, logs.String(), "recover")
			sw.AssertExpectations(t)
		})
	}
}

func TestTrackerSourceBypassDigestCheck(t *testing.T) {
	t.Parallel()

	// Setup fake registry
	var requests atomic.Int64
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer registry.Close()
	host := strings.TrimPrefix(registry.URL, "http://")

	// Setup services and expectations
	sw := source.NewTestsServicesWrapper()
	sw.Ec.Test(t)
	sw.Svc.Cfg.Set("tracker.bypassDigestCheck", true)
	data, err := json.Marshal(hub.ContainerImageData{Tags: []hub.ContainerImageTag{
		{Name: "1.0.0", Mutable: false},
	}})
	require.NoError(t, err)
	i := &hub.TrackerSourceInput{
		Repository: &hub.Repository{
			RepositoryID: "repo1",
			URL:          hub.RepositoryOCIPrefix + host + "/ns/img",
			Data:         data,
		},
		RepositoryMetadata: &hub.RepositoryMetadata{},
		PackagesRegistered: map[string]string{
			"img@1.0.0": "digest1",
		},
		Svc: sw.Svc,
	}
	sw.Ec.On("Append", "repo1", mock.Anything).Return().Once()

	// Run test and check expectations: the registered immutable tag is
	// processed again instead of being returned as not changed
	packages, err := NewTrackerSource(i).GetPackagesAvailable()
	require.NoError(t, err)
	assert.Empty(t, packages)
	assert.Positive(t, requests.Load())
	sw.AssertExpectations(t)
}

func TestTrackerSourceNullRepositoryData(t *testing.T) {
	t.Parallel()

	sw := source.NewTestsServicesWrapper()
	i := &hub.TrackerSourceInput{
		Repository: &hub.Repository{
			RepositoryID: "repo1",
			URL:          hub.RepositoryOCIPrefix + "registry.io/ns/img",
			Data:         json.RawMessage("null"),
		},
		Svc: sw.Svc,
	}

	packages, err := NewTrackerSource(i).GetPackagesAvailable()
	require.NoError(t, err)
	assert.Empty(t, packages)
	sw.AssertExpectations(t)
}

func TestPreparePackageNullMaintainer(t *testing.T) {
	t.Parallel()

	manifest := `{
		"schemaVersion": 2,
		"mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": {"mediaType": "application/vnd.oci.image.config.v1+json", "size": 2, "digest": "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"},
		"layers": [],
		"annotations": {
			"org.opencontainers.image.created": "2024-01-01T00:00:00Z",
			"org.opencontainers.image.description": "Test image",
			"io.artifacthub.package.readme-url": "https://example.com/README.md",
			"io.artifacthub.package.maintainers": "[null]"
		}
	}`
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/ns/img/manifests/1.0.0":
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			_, _ = w.Write([]byte(manifest))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer registry.Close()
	host := strings.TrimPrefix(registry.URL, "http://")

	sw := source.NewTestsServicesWrapper()
	readmeReq, _ := httpw.NewRequest("GET", "https://example.com/README.md", nil)
	readmeReq = readmeReq.WithContext(sw.Svc.Ctx)
	sw.Hc.On("Do", readmeReq).Return(&http.Response{
		Body:       io.NopCloser(strings.NewReader("readme")),
		StatusCode: http.StatusOK,
	}, nil)
	sw.Sc.On("HasCosignSignature", sw.Svc.Ctx, host+"/ns/img:1.0.0", "", "").Return(false, nil)

	_, err := PreparePackage(
		sw.Svc.Ctx,
		sw.Svc.Cfg,
		sw.Hc,
		sw.Is,
		sw.Sc,
		&hub.Repository{URL: hub.RepositoryOCIPrefix + host + "/ns/img"},
		"1.0.0",
	)
	assert.ErrorContains(t, err, "invalid maintainers value")
	sw.AssertExpectations(t)
}

func TestGetLabelsFromConfig(t *testing.T) {
	t.Parallel()

	t.Run("config within the limit", func(t *testing.T) {
		t.Parallel()

		image := &imageMock{labels: map[string]string{"key": "value"}}
		labels, err := getLabelsFromConfig(image, &v1.Manifest{
			Config: v1.Descriptor{Size: maxConfigSize},
		})
		require.NoError(t, err)
		assert.Equal(t, image.labels, labels)
		assert.True(t, image.configRead)
	})

	t.Run("config larger than the limit", func(t *testing.T) {
		t.Parallel()

		image := &imageMock{}
		labels, err := getLabelsFromConfig(image, &v1.Manifest{
			Config: v1.Descriptor{Size: maxConfigSize + 1},
		})
		require.ErrorIs(t, err, limits.ErrContentTooLarge)
		assert.Nil(t, labels)
		assert.False(t, image.configRead)
	})

	t.Run("config with an invalid size", func(t *testing.T) {
		t.Parallel()

		// The registry client considers -1 an unknown size, and it does not
		// limit what it reads in that case
		for _, size := range []int64{0, -1, -100} {
			image := &imageMock{}
			labels, err := getLabelsFromConfig(image, &v1.Manifest{
				Config: v1.Descriptor{Size: size},
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid size")
			assert.Nil(t, labels)
			assert.False(t, image.configRead)
		}
	})
}

func TestGetContent(t *testing.T) {
	t.Parallel()

	const contentURL = "https://example.com/README.md"
	ctx := context.Background()
	req, _ := httpw.NewRequest("GET", contentURL, nil)
	req = req.WithContext(ctx)

	t.Run("content within the limit", func(t *testing.T) {
		t.Parallel()

		hc := &tests.HTTPClientMock{}
		hc.On("Do", req).Return(&http.Response{
			Body:       io.NopCloser(strings.NewReader("readme")),
			StatusCode: http.StatusOK,
		}, nil)

		data, err := getContent(ctx, hc, contentURL, 6)
		require.NoError(t, err)
		assert.Equal(t, []byte("readme"), data)
		hc.AssertExpectations(t)
	})

	t.Run("content larger than the limit", func(t *testing.T) {
		t.Parallel()

		hc := &tests.HTTPClientMock{}
		hc.On("Do", req).Return(&http.Response{
			Body:       io.NopCloser(strings.NewReader("readme")),
			StatusCode: http.StatusOK,
		}, nil)

		data, err := getContent(ctx, hc, contentURL, 5)
		require.ErrorIs(t, err, limits.ErrContentTooLarge)
		assert.Nil(t, data)
		hc.AssertExpectations(t)
	})

	t.Run("unexpected status code received", func(t *testing.T) {
		t.Parallel()

		hc := &tests.HTTPClientMock{}
		hc.On("Do", req).Return(&http.Response{
			Body:       io.NopCloser(strings.NewReader("")),
			StatusCode: http.StatusNotFound,
		}, nil)

		data, err := getContent(ctx, hc, contentURL, 5)
		require.Error(t, err)
		assert.Nil(t, data)
		hc.AssertExpectations(t)
	})
}

// imageMock is a v1.Image implementation that only provides a config file,
// keeping track of whether it has been read.
type imageMock struct {
	v1.Image

	configRead bool
	labels     map[string]string
}

// ConfigFile implements the v1.Image interface.
func (i *imageMock) ConfigFile() (*v1.ConfigFile, error) {
	i.configRead = true
	return &v1.ConfigFile{Config: v1.Config{Labels: i.labels}}, nil
}
