package helm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/artifacthub/hub/internal/httpw"
	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/limits"
	"github.com/artifacthub/hub/internal/oci"
	"github.com/artifacthub/hub/internal/pkg"
	"github.com/artifacthub/hub/internal/repo"
	"github.com/artifacthub/hub/internal/tests"
	"github.com/artifacthub/hub/internal/tracker/source"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	helmrepo "helm.sh/helm/v3/pkg/repo"
)

func TestTrackerSource(t *testing.T) {
	basePkg := &hub.Package{
		Name:        "pkg1",
		IsOperator:  true,
		Description: "Package1 chart",
		License:     "Apache-2.0",
		Links: []*hub.Link{
			{
				Name: "link1",
				URL:  "https://link1.url",
			},
			{
				Name: "link2",
				URL:  "https://link2.url",
			},
		},
		Capabilities: "basic install",
		CRDs: []interface{}{
			map[string]interface{}{
				"kind":        "MyKind",
				"version":     "v1",
				"name":        "mykind",
				"displayName": "My Kind",
				"description": "Some nice description",
			},
		},
		CRDsExamples: []interface{}{
			map[string]interface{}{
				"apiVersion": "v1",
				"kind":       "MyKind",
				"metadata": map[string]interface{}{
					"name": "mykind",
				},
				"spec": interface{}(nil),
			},
		},
		Data: map[string]interface{}{
			apiVersionKey:  "v2",
			kubeVersionKey: ">= 1.13.0 < 1.15.0",
			typeKey:        "application",
		},
		Version:    "1.0.0",
		AppVersion: "1.0.0",
		ContentURL: "https://repo.url/pkg1-1.0.0.tgz",
		Maintainers: []*hub.Maintainer{
			{
				Name:  "me-updated",
				Email: "me@me.com",
			},
			{
				Name:  "me2",
				Email: "me2@me.com",
			},
		},
		ContainersImages: []*hub.ContainerImage{
			{
				Name:  "img1",
				Image: "repo/img1:1.0.0",
			},
			{
				Name:        "img2",
				Image:       "repo/img2:2.0.0",
				Whitelisted: true,
			},
		},
		Changes: []*hub.Change{
			{
				Description: "Added cool feature",
			},
			{
				Description: "Fixed minor bug",
			},
		},
		Recommendations: []*hub.Recommendation{
			{
				URL: "https://artifacthub.io/packages/helm/artifact-hub/artifact-hub",
			},
		},
		Screenshots: []*hub.Screenshot{
			{
				Title: "Screenshot 1",
				URL:   "https://artifacthub.io/screenshot1.jpg",
			},
		},
		SignKey: &hub.SignKey{
			Fingerprint: "0011223344",
			URL:         "https://key.url",
		},
		ContainsSecurityUpdates: true,
		Prerelease:              true,
		TS:                      0,
	}
	logoImageURL := "http://icon.url"

	t.Run("error loading repository index file", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "https://repo.url",
			},
			Svc: sw.Svc,
		}
		il := &repo.HelmIndexLoaderMock{}
		il.On("LoadIndex", i.Repository).Return(nil, "", tests.ErrFake)

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.Nil(t, packages)
		assert.True(t, errors.Is(err, tests.ErrFake))
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("repository index mismatch", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "https://repo.url",
			},
			RepositoryDigest: "digest",
			Svc:              sw.Svc,
		}
		il := &repo.HelmIndexLoaderMock{}
		il.On("LoadIndex", i.Repository).Return(&helmrepo.IndexFile{
			Entries: map[string]helmrepo.ChartVersions{
				"pkg1": []*helmrepo.ChartVersion{
					{
						Metadata: &chart.Metadata{
							APIVersion: "v2",
							Name:       "pkg1",
							Version:    "1.0.0",
						},
						URLs: []string{
							"https://repo.url/pkg1-1.0.0.tgz",
						},
					},
				},
			},
		}, "other-digest", nil)

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.Nil(t, packages)
		assert.Equal(t, errRepositoryIndexMismatch, err)
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("error loading oci repository tags", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "oci://registry/namespace/chart",
			},
			Svc: sw.Svc,
		}
		tg := &oci.TagsGetterMock{}
		tg.On("Tags", i.Svc.Ctx, i.Repository, true).Return(nil, tests.ErrFake)

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withOCITagsGetter(tg)).GetPackagesAvailable()
		assert.Nil(t, packages)
		assert.True(t, errors.Is(err, tests.ErrFake))
		tg.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("invalid package version", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "https://repo.url",
			},
			Svc: sw.Svc,
		}
		il := &repo.HelmIndexLoaderMock{}
		il.On("LoadIndex", i.Repository).Return(&helmrepo.IndexFile{
			Entries: map[string]helmrepo.ChartVersions{
				"pkg1": []*helmrepo.ChartVersion{
					{
						Metadata: &chart.Metadata{
							APIVersion: "v2",
							Name:       "pkg1",
							Version:    "invalid",
						},
					},
				},
			},
		}, "", nil)
		expectedErr := "error preparing package: invalid package version: invalid semantic version (package: pkg1 version: invalid)"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("invalid package version (no urls)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "https://repo.url",
			},
			Svc: sw.Svc,
		}
		il := &repo.HelmIndexLoaderMock{}
		il.On("LoadIndex", i.Repository).Return(&helmrepo.IndexFile{
			Entries: map[string]helmrepo.ChartVersions{
				"pkg1": []*helmrepo.ChartVersion{
					{
						Metadata: &chart.Metadata{
							APIVersion: "v2",
							Name:       "pkg1",
							Version:    "1.0.0",
						},
					},
				},
			},
		}, "", nil)
		expectedErr := "error preparing package: chart version does not contain any url (package: pkg1 version: 1.0.0)"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("error loading chart archive (http)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "https://repo.url",
			},
			Svc: sw.Svc,
		}
		il := &repo.HelmIndexLoaderMock{}
		il.On("LoadIndex", i.Repository).Return(&helmrepo.IndexFile{
			Entries: map[string]helmrepo.ChartVersions{
				"pkg1": []*helmrepo.ChartVersion{
					{
						Metadata: &chart.Metadata{
							APIVersion: "v2",
							Name:       "pkg1",
							Version:    "1.0.0",
						},
						URLs: []string{
							"https://repo.url/pkg1-1.0.0.tgz",
						},
					},
				},
			},
		}, "", nil)
		req, _ := httpw.NewRequest("GET", "https://repo.url/pkg1-1.0.0.tgz", nil)
		req.Header.Set("Accept-Encoding", "identity")
		sw.Hc.On("Do", req).Return(nil, tests.ErrFake)
		expectedErr := "error preparing package: error loading chart (https://repo.url/pkg1-1.0.0.tgz): fake error for tests (package: pkg1 version: 1.0.0)"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("error loading chart archive - not found (http)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "https://repo.url",
			},
			Svc: sw.Svc,
		}
		il := &repo.HelmIndexLoaderMock{}
		il.On("LoadIndex", i.Repository).Return(&helmrepo.IndexFile{
			Entries: map[string]helmrepo.ChartVersions{
				"pkg1": []*helmrepo.ChartVersion{
					{
						Metadata: &chart.Metadata{
							APIVersion: "v2",
							Name:       "pkg1",
							Version:    "1.0.0",
						},
						URLs: []string{
							"https://repo.url/pkg1-1.0.0.tgz",
						},
					},
				},
			},
		}, "", nil)
		req, _ := httpw.NewRequest("GET", "https://repo.url/pkg1-1.0.0.tgz", nil)
		req.Header.Set("Accept-Encoding", "identity")
		sw.Hc.On("Do", req).Return(&http.Response{
			Body:       io.NopCloser(strings.NewReader("")),
			StatusCode: http.StatusNotFound,
		}, nil)
		expectedErr := "error preparing package: error loading chart (https://repo.url/pkg1-1.0.0.tgz): not found (package: pkg1 version: 1.0.0)"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("error loading chart archive (oci)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "oci://registry/namespace/chart",
			},
			Svc: sw.Svc,
		}
		tg := &oci.TagsGetterMock{}
		tg.On("Tags", i.Svc.Ctx, i.Repository, true).Return([]string{"1.0.0"}, nil)
		ref := strings.TrimPrefix(i.Repository.URL, hub.RepositoryOCIPrefix) + ":1.0.0"
		sw.Op.On("PullLayer", mock.Anything, ref, ChartContentLayerMediaType, "", "", int64(DefaultMaxChartArchiveSize)).
			Return(ocispec.Descriptor{}, nil, oci.ErrArtifactNotFound)
		expectedErr := "error preparing package: error loading chart (oci://registry/namespace/chart:1.0.0): artifact not found (package: chart version: 1.0.0)"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withOCITagsGetter(tg)).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		tg.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("error loading chart archive - too large (http)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		sw.Svc.Cfg.Set(MaxChartArchiveSizeKey, 10)
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "https://repo.url",
			},
			Svc: sw.Svc,
		}
		il := &repo.HelmIndexLoaderMock{}
		il.On("LoadIndex", i.Repository).Return(&helmrepo.IndexFile{
			Entries: map[string]helmrepo.ChartVersions{
				"pkg1": []*helmrepo.ChartVersion{
					{
						Metadata: &chart.Metadata{
							APIVersion: "v2",
							Name:       "pkg1",
							Version:    "1.0.0",
						},
						URLs: []string{
							"https://repo.url/pkg1-1.0.0.tgz",
						},
					},
				},
			},
		}, "", nil)
		f, _ := os.Open("testdata/pkg1-1.0.0.tgz")
		req, _ := httpw.NewRequest("GET", "https://repo.url/pkg1-1.0.0.tgz", nil)
		req.Header.Set("Accept-Encoding", "identity")
		sw.Hc.On("Do", req).Return(&http.Response{
			Body:       f,
			StatusCode: http.StatusOK,
		}, nil)
		expectedErr := "error preparing package: error loading chart (https://repo.url/pkg1-1.0.0.tgz): error reading chart archive: content too large (limit: 10 bytes) (package: pkg1 version: 1.0.0)"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("error loading chart archive - too large (oci)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		sw.Svc.Cfg.Set(MaxChartArchiveSizeKey, 10)
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "oci://registry/namespace/chart",
			},
			Svc: sw.Svc,
		}
		tg := &oci.TagsGetterMock{}
		tg.On("Tags", i.Svc.Ctx, i.Repository, true).Return([]string{"1.0.0"}, nil)
		ref := strings.TrimPrefix(i.Repository.URL, hub.RepositoryOCIPrefix) + ":1.0.0"
		sw.Op.On("PullLayer", mock.Anything, ref, ChartContentLayerMediaType, "", "", int64(10)).
			Return(ocispec.Descriptor{}, nil, limits.ContentTooLargeError(10))
		expectedErr := "error preparing package: error loading chart (oci://registry/namespace/chart:1.0.0): content too large (limit: 10 bytes) (package: chart version: 1.0.0)"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withOCITagsGetter(tg)).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		tg.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("provenance file too large, package returned anyway", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "https://repo.url",
			},
			Svc: sw.Svc,
		}
		il := &repo.HelmIndexLoaderMock{}
		il.On("LoadIndex", i.Repository).Return(&helmrepo.IndexFile{
			Entries: map[string]helmrepo.ChartVersions{
				"pkg1": []*helmrepo.ChartVersion{
					{
						Metadata: &chart.Metadata{
							APIVersion: "v2",
							Name:       "pkg1",
							Version:    "1.0.0",
						},
						URLs: []string{
							"https://repo.url/pkg1-1.0.0.tgz",
						},
					},
				},
			},
		}, "", nil)
		f, _ := os.Open("testdata/pkg1-1.0.0.tgz")
		reqChart, _ := httpw.NewRequest("GET", "https://repo.url/pkg1-1.0.0.tgz", nil)
		reqChart.Header.Set("Accept-Encoding", "identity")
		sw.Hc.On("Do", reqChart).Return(&http.Response{
			Body:       f,
			StatusCode: http.StatusOK,
		}, nil)
		reqProv, _ := httpw.NewRequest("GET", "https://repo.url/pkg1-1.0.0.tgz.prov", nil)
		sw.Hc.On("Do", reqProv).Return(&http.Response{
			Body:       io.NopCloser(bytes.NewReader(make([]byte, maxProvenanceFileSize+1))),
			StatusCode: http.StatusOK,
		}, nil)
		sw.Is.On("DownloadAndSaveImage", sw.Svc.Ctx, logoImageURL).Return("logoImageID", nil)
		expectedErr := "error checking provenance file: error reading provenance file: content too large (limit: 1048576 bytes) (package: pkg1 version: 1.0.0)"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		p.LogoURL = logoImageURL
		p.LogoImageID = "logoImageID"
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("error getting logo image, package returned anyway", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "https://repo.url",
			},
			Svc: sw.Svc,
		}
		il := &repo.HelmIndexLoaderMock{}
		il.On("LoadIndex", i.Repository).Return(&helmrepo.IndexFile{
			Entries: map[string]helmrepo.ChartVersions{
				"pkg1": []*helmrepo.ChartVersion{
					{
						Metadata: &chart.Metadata{
							APIVersion: "v2",
							Name:       "pkg1",
							Version:    "1.0.0",
							Icon:       logoImageURL,
						},
						URLs: []string{
							"https://repo.url/pkg1-1.0.0.tgz",
						},
					},
				},
			},
		}, "", nil)
		f, _ := os.Open("testdata/pkg1-1.0.0.tgz")
		reqChart, _ := httpw.NewRequest("GET", "https://repo.url/pkg1-1.0.0.tgz", nil)
		reqChart.Header.Set("Accept-Encoding", "identity")
		sw.Hc.On("Do", reqChart).Return(&http.Response{
			Body:       f,
			StatusCode: http.StatusOK,
		}, nil)
		reqProv, _ := httpw.NewRequest("GET", "https://repo.url/pkg1-1.0.0.tgz.prov", nil)
		sw.Hc.On("Do", reqProv).Return(&http.Response{
			Body:       io.NopCloser(strings.NewReader("")),
			StatusCode: http.StatusNotFound,
		}, nil)
		sw.Is.On("DownloadAndSaveImage", sw.Svc.Ctx, logoImageURL).Return("", tests.ErrFake)
		expectedErr := "error getting logo image http://icon.url: fake error for tests (package: pkg1 version: 1.0.0)"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("one package returned, no errors (http)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "https://repo.url",
			},
			Svc: sw.Svc,
		}
		il := &repo.HelmIndexLoaderMock{}
		il.On("LoadIndex", i.Repository).Return(&helmrepo.IndexFile{
			Entries: map[string]helmrepo.ChartVersions{
				"pkg1": []*helmrepo.ChartVersion{
					{
						Metadata: &chart.Metadata{
							APIVersion: "v2",
							Name:       "pkg1",
							Version:    "1.0.0",
							Icon:       logoImageURL,
						},
						URLs: []string{
							"https://repo.url/pkg1-1.0.0.tgz",
						},
					},
				},
			},
		}, "", nil)
		f, _ := os.Open("testdata/pkg1-1.0.0.tgz")
		reqChart, _ := httpw.NewRequest("GET", "https://repo.url/pkg1-1.0.0.tgz", nil)
		reqChart.Header.Set("Accept-Encoding", "identity")
		sw.Hc.On("Do", reqChart).Return(&http.Response{
			Body:       f,
			StatusCode: http.StatusOK,
		}, nil)
		reqProv, _ := httpw.NewRequest("GET", "https://repo.url/pkg1-1.0.0.tgz.prov", nil)
		sw.Hc.On("Do", reqProv).Return(&http.Response{
			Body:       io.NopCloser(strings.NewReader("")),
			StatusCode: http.StatusNotFound,
		}, nil)
		sw.Is.On("DownloadAndSaveImage", sw.Svc.Ctx, logoImageURL).Return("logoImageID", nil)

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		p.LogoURL = logoImageURL
		p.LogoImageID = "logoImageID"
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("one package returned, no errors (oci)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL: "oci://registry/namespace/pkg1",
			},
			Svc: sw.Svc,
		}
		ref := strings.TrimPrefix(i.Repository.URL, hub.RepositoryOCIPrefix) + ":1.0.0"
		tg := &oci.TagsGetterMock{}
		tg.On("Tags", i.Svc.Ctx, i.Repository, true).Return([]string{"1.0.0"}, nil)
		sw.Sc.On("HasCosignSignature", i.Svc.Ctx, ref, "", "").Return(true, nil)
		data, _ := os.ReadFile("testdata/pkg1-1.0.0.tgz")
		sw.Op.On("PullLayer", mock.Anything, ref, ChartContentLayerMediaType, "", "", int64(DefaultMaxChartArchiveSize)).
			Return(ocispec.Descriptor{}, data, nil)
		sw.Op.On("PullLayer", mock.Anything, ref, ChartProvenanceLayerMediaType, "", "", int64(maxProvenanceFileSize)).
			Return(ocispec.Descriptor{}, nil, oci.ErrLayerNotFound)
		sw.Is.On("DownloadAndSaveImage", sw.Svc.Ctx, logoImageURL).Return("logoImageID", nil)

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withOCITagsGetter(tg)).GetPackagesAvailable()
		p := source.ClonePackage(basePkg)
		p.ContentURL = "oci://registry/namespace/pkg1:1.0.0"
		p.Repository = i.Repository
		p.LogoURL = logoImageURL
		p.LogoImageID = "logoImageID"
		p.Signed = true
		p.Signatures = []string{"cosign"}
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		tg.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

}

func TestTrackerSourceCredentials(t *testing.T) {
	// Logo of the chart used in the tests
	logoImageURL := "http://icon.url"

	// Helpers to set up a private repository and an index file that lists a
	// single chart version located at the url provided
	newInput := func(sw *source.TestsServicesWrapper, repoURL string) *hub.TrackerSourceInput {
		return &hub.TrackerSourceInput{
			Repository: &hub.Repository{
				URL:      repoURL,
				AuthUser: "user",
				AuthPass: "pass",
			},
			Svc: sw.Svc,
		}
	}
	newIndexLoader := func(i *hub.TrackerSourceInput, chartURL string) *repo.HelmIndexLoaderMock {
		il := &repo.HelmIndexLoaderMock{}
		il.On("LoadIndex", i.Repository).Return(&helmrepo.IndexFile{
			Entries: map[string]helmrepo.ChartVersions{
				"pkg1": []*helmrepo.ChartVersion{
					{
						Metadata: &chart.Metadata{
							APIVersion: "v2",
							Name:       "pkg1",
							Version:    "1.0.0",
						},
						URLs: []string{chartURL},
					},
				},
			},
		}, "", nil)
		return il
	}

	testCases := []struct {
		desc            string
		chartURL        string
		resolvedURL     string
		provURL         string
		credentialsSent bool
	}{
		{
			desc:            "chart located in the repository",
			chartURL:        "https://repo.url/charts/pkg1-1.0.0.tgz",
			resolvedURL:     "https://repo.url/charts/pkg1-1.0.0.tgz",
			provURL:         "https://repo.url/charts/pkg1-1.0.0.tgz.prov",
			credentialsSent: true,
		},
		{
			desc:            "chart located in the repository (relative url)",
			chartURL:        "pkg1-1.0.0.tgz",
			resolvedURL:     "https://repo.url/charts/pkg1-1.0.0.tgz",
			provURL:         "https://repo.url/charts/pkg1-1.0.0.tgz.prov",
			credentialsSent: true,
		},
		{
			desc:            "chart located in the same host using a different path",
			chartURL:        "https://repo.url/other/pkg1-1.0.0.tgz",
			resolvedURL:     "https://repo.url/other/pkg1-1.0.0.tgz",
			provURL:         "https://repo.url/other/pkg1-1.0.0.tgz.prov",
			credentialsSent: true,
		},
		{
			desc:            "chart located in the repository (url with query string)",
			chartURL:        "https://repo.url/charts/pkg1-1.0.0.tgz?key=value",
			resolvedURL:     "https://repo.url/charts/pkg1-1.0.0.tgz?key=value",
			provURL:         "https://repo.url/charts/pkg1-1.0.0.tgz.prov?key=value",
			credentialsSent: true,
		},
		{
			desc:            "chart located in the repository host (url with no path)",
			chartURL:        "https://repo.url",
			resolvedURL:     "https://repo.url",
			provURL:         "https://repo.url/.prov",
			credentialsSent: true,
		},
		{
			desc:            "chart located in a different host",
			chartURL:        "https://other.url/charts/pkg1-1.0.0.tgz",
			resolvedURL:     "https://other.url/charts/pkg1-1.0.0.tgz",
			provURL:         "https://other.url/charts/pkg1-1.0.0.tgz.prov",
			credentialsSent: false,
		},
		{
			desc:            "chart located in a subdomain of the repository host",
			chartURL:        "https://sub.repo.url/charts/pkg1-1.0.0.tgz",
			resolvedURL:     "https://sub.repo.url/charts/pkg1-1.0.0.tgz",
			provURL:         "https://sub.repo.url/charts/pkg1-1.0.0.tgz.prov",
			credentialsSent: false,
		},
		{
			desc:            "chart located in the same host using a different port",
			chartURL:        "https://repo.url:8443/charts/pkg1-1.0.0.tgz",
			resolvedURL:     "https://repo.url:8443/charts/pkg1-1.0.0.tgz",
			provURL:         "https://repo.url:8443/charts/pkg1-1.0.0.tgz.prov",
			credentialsSent: false,
		},
		{
			desc:            "chart located in the same host using a different scheme",
			chartURL:        "http://repo.url/charts/pkg1-1.0.0.tgz",
			resolvedURL:     "http://repo.url/charts/pkg1-1.0.0.tgz",
			provURL:         "http://repo.url/charts/pkg1-1.0.0.tgz.prov",
			credentialsSent: false,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			// Setup services and expectations
			sw := source.NewTestsServicesWrapper()
			i := newInput(sw, "https://repo.url/charts")
			il := newIndexLoader(i, tc.chartURL)
			f, _ := os.Open("testdata/pkg1-1.0.0.tgz")
			reqChart, _ := httpw.NewRequest("GET", tc.resolvedURL, nil)
			reqChart.Header.Set("Accept-Encoding", "identity")
			reqProv, _ := httpw.NewRequest("GET", tc.provURL, nil)
			if tc.credentialsSent {
				reqChart.SetBasicAuth("user", "pass")
				reqProv.SetBasicAuth("user", "pass")
			}
			sw.Hc.On("Do", reqChart).Return(&http.Response{
				Body:       f,
				StatusCode: http.StatusOK,
			}, nil)
			sw.Hc.On("Do", reqProv).Return(&http.Response{
				Body:       io.NopCloser(strings.NewReader("")),
				StatusCode: http.StatusNotFound,
			}, nil)
			sw.Is.On("DownloadAndSaveImage", sw.Svc.Ctx, logoImageURL).Return("logoImageID", nil)

			// Run test and check expectations
			packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
			assert.NoError(t, err)
			assert.Len(t, packages, 1)
			il.AssertExpectations(t)
			sw.AssertExpectations(t)
		})
	}

	t.Run("error loading chart located in a different host", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := newInput(sw, "https://repo.url/charts")
		il := newIndexLoader(i, "https://other.url/charts/pkg1-1.0.0.tgz")
		reqChart, _ := httpw.NewRequest("GET", "https://other.url/charts/pkg1-1.0.0.tgz", nil)
		reqChart.Header.Set("Accept-Encoding", "identity")
		sw.Hc.On("Do", reqChart).Return(&http.Response{
			Body:       io.NopCloser(strings.NewReader("")),
			StatusCode: http.StatusUnauthorized,
		}, nil)
		expectedErr := "error preparing package: error loading chart (https://other.url/charts/pkg1-1.0.0.tgz): " +
			"unexpected status code received: 401 " +
			"(repository credentials not sent: chart not located in the origin of the repository url) " +
			"(package: pkg1 version: 1.0.0)"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.NoError(t, err)
		assert.Empty(t, packages)
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("chart located in a different registry (oci url in index file)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := newInput(sw, "https://repo.url/charts")
		il := newIndexLoader(i, "oci://registry/namespace/pkg1:1.0.0")
		ref := "registry/namespace/pkg1:1.0.0"
		data, _ := os.ReadFile("testdata/pkg1-1.0.0.tgz")
		sw.Op.On("PullLayer", mock.Anything, ref, ChartContentLayerMediaType, "", "", int64(DefaultMaxChartArchiveSize)).
			Return(ocispec.Descriptor{}, data, nil)
		sw.Op.On("PullLayer", mock.Anything, ref, ChartProvenanceLayerMediaType, "", "", int64(maxProvenanceFileSize)).
			Return(ocispec.Descriptor{}, nil, oci.ErrLayerNotFound)
		sw.Sc.On("HasCosignSignature", i.Svc.Ctx, ref, "", "").Return(false, nil)
		sw.Is.On("DownloadAndSaveImage", sw.Svc.Ctx, logoImageURL).Return("logoImageID", nil)

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withIndexLoader(il)).GetPackagesAvailable()
		assert.NoError(t, err)
		assert.Len(t, packages, 1)
		il.AssertExpectations(t)
		sw.AssertExpectations(t)
	})

	t.Run("chart located in the repository (oci)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := newInput(sw, "oci://registry/namespace/pkg1")
		ref := "registry/namespace/pkg1:1.0.0"
		tg := &oci.TagsGetterMock{}
		tg.On("Tags", i.Svc.Ctx, i.Repository, true).Return([]string{"1.0.0"}, nil)
		data, _ := os.ReadFile("testdata/pkg1-1.0.0.tgz")
		sw.Op.On("PullLayer", mock.Anything, ref, ChartContentLayerMediaType, "user", "pass", int64(DefaultMaxChartArchiveSize)).
			Return(ocispec.Descriptor{}, data, nil)
		sw.Op.On("PullLayer", mock.Anything, ref, ChartProvenanceLayerMediaType, "user", "pass", int64(maxProvenanceFileSize)).
			Return(ocispec.Descriptor{}, nil, oci.ErrLayerNotFound)
		sw.Sc.On("HasCosignSignature", i.Svc.Ctx, ref, "user", "pass").Return(false, nil)
		sw.Is.On("DownloadAndSaveImage", sw.Svc.Ctx, logoImageURL).Return("logoImageID", nil)

		// Run test and check expectations
		packages, err := NewTrackerSource(i, withOCITagsGetter(tg)).GetPackagesAvailable()
		assert.NoError(t, err)
		assert.Len(t, packages, 1)
		tg.AssertExpectations(t)
		sw.AssertExpectations(t)
	})
}

func TestLoadChartArchiveChartSize(t *testing.T) {
	t.Parallel()

	// A chart whose packaged charts are within the limits Helm applies to
	// each archive, but that exceed the size allowed when put together
	subchart := newArchive(t,
		archiveEntry{"subchart/Chart.yaml", []byte("apiVersion: v2\nname: subchart\nversion: 1.0.0\n")},
		archiveEntry{"subchart/files/a", make([]byte, 4<<20)},
		archiveEntry{"subchart/files/b", make([]byte, 4<<20)},
	)
	const subcharts = maxChartSize/(8<<20) + 1
	entries := make([]archiveEntry, 0, subcharts+1)
	entries = append(entries, archiveEntry{"chart/Chart.yaml", []byte("apiVersion: v2\nname: chart\nversion: 1.0.0\n")})
	for i := range subcharts {
		entries = append(entries, archiveEntry{fmt.Sprintf("chart/charts/subchart%d-1.0.0.tgz", i), subchart})
	}
	archive := newArchive(t, entries...)
	require.Less(t, len(archive), DefaultMaxChartArchiveSize)

	hc := &tests.HTTPClientMock{}
	hc.On("Do", mock.Anything).Return(&http.Response{
		Body:       io.NopCloser(bytes.NewReader(archive)),
		StatusCode: http.StatusOK,
	}, nil)
	u, _ := url.Parse("https://repo.url/chart-1.0.0.tgz")

	chrt, err := LoadChartArchive(context.Background(), u, &LoadChartArchiveOptions{Hc: hc})
	require.ErrorIs(t, err, limits.ErrContentTooLarge)
	assert.Contains(t, err.Error(), "error reading chart archive content")
	assert.Nil(t, chrt)
}

func TestLoadChartArchiveSizeWarning(t *testing.T) {
	t.Parallel()

	archive, err := os.ReadFile("testdata/pkg1-1.0.0.tgz")
	require.NoError(t, err)
	u, _ := url.Parse("https://repo.url/pkg1-1.0.0.tgz")

	testCases := []struct {
		name       string
		maxSize    int64
		withLogger bool
		warned     bool
	}{
		{"archive over half of the limit", int64(2*len(archive)) - 1, true, true},
		{"archive at half of the limit", int64(2 * len(archive)), true, false},
		{"no logger provided", int64(2*len(archive)) - 1, false, false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			hc := &tests.HTTPClientMock{}
			hc.On("Do", mock.Anything).Return(&http.Response{
				Body:       io.NopCloser(bytes.NewReader(archive)),
				StatusCode: http.StatusOK,
			}, nil)
			var logs bytes.Buffer
			opts := &LoadChartArchiveOptions{Hc: hc, MaxSize: tc.maxSize}
			if tc.withLogger {
				logger := zerolog.New(&logs)
				opts.Logger = &logger
			}

			chrt, err := LoadChartArchive(context.Background(), u, opts)
			require.NoError(t, err)
			assert.Equal(t, "pkg1", chrt.Metadata.Name)
			if tc.warned {
				assert.Contains(t, logs.String(), "chart archive size is over half of the limit")
				assert.Contains(t, logs.String(), u.String())
			} else {
				assert.Empty(t, logs.String())
			}
		})
	}
}

func TestTrackerSourceIgnoredPackages(t *testing.T) {
	t.Parallel()

	chartVersion := func(version, digest string) *helmrepo.ChartVersion {
		return &helmrepo.ChartVersion{
			Metadata: &chart.Metadata{
				APIVersion: "v2",
				Name:       "pkg1",
				Version:    version,
				Icon:       "http://icon.url",
			},
			URLs:   []string{"https://repo.url/pkg1-" + version + ".tgz"},
			Digest: digest,
		}
	}

	testCases := []struct {
		desc               string
		repositoryURL      string
		ignore             []*hub.RepositoryIgnoreEntry
		packagesRegistered map[string]string
		chartVersions      []*helmrepo.ChartVersion // Used in http repositories
		tags               []string                 // Used in oci repositories
		expectedPackages   []*hub.Package
	}{
		{
			desc:          "ignored package not prepared (http)",
			repositoryURL: "https://repo.url",
			ignore:        []*hub.RepositoryIgnoreEntry{{Name: "pkg1"}},
			chartVersions: []*helmrepo.ChartVersion{chartVersion("1.0.0", "")},
		},
		{
			desc:               "only versions not ignored returned (http)",
			repositoryURL:      "https://repo.url",
			ignore:             []*hub.RepositoryIgnoreEntry{{Name: "pkg1", Version: `^1\.0\.0$`}},
			packagesRegistered: map[string]string{"pkg1@1.1.0": "digest2"},
			chartVersions: []*helmrepo.ChartVersion{
				chartVersion("v1.0.0", "digest1"),
				chartVersion("1.1.0", "digest2"),
			},
			expectedPackages: []*hub.Package{
				{
					Name:       "pkg1",
					Version:    "1.1.0",
					Digest:     "digest2",
					ContentURL: "https://repo.url/pkg1-1.1.0.tgz",
				},
			},
		},
		{
			desc:               "ignored package registered with the same digest not returned (http)",
			repositoryURL:      "https://repo.url",
			ignore:             []*hub.RepositoryIgnoreEntry{{Name: "pkg1", Version: `^1\.0\.0$`}},
			packagesRegistered: map[string]string{"pkg1@1.0.0": "digest1"},
			chartVersions:      []*helmrepo.ChartVersion{chartVersion("1.0.0", "digest1")},
		},
		{
			desc:               "only versions not ignored returned (oci)",
			repositoryURL:      "oci://registry/namespace/pkg1",
			ignore:             []*hub.RepositoryIgnoreEntry{{Name: "pkg1", Version: `^1\.0\.0$`}},
			packagesRegistered: map[string]string{"pkg1@1.1.0": ""},
			tags:               []string{"1.0.0", "1.1.0"},
			expectedPackages: []*hub.Package{
				{
					Name:       "pkg1",
					Version:    "1.1.0",
					ContentURL: "oci://registry/namespace/pkg1:1.1.0",
				},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			// Setup services and expectations. Unexpected calls to the mocks
			// must fail the test, as a panic inside a worker would be
			// recovered and the package silently dropped.
			sw := source.NewTestsServicesWrapper()
			sw.Ec.Test(t)
			sw.Hc.Test(t)
			sw.Op.Test(t)
			sw.Is.Test(t)
			sw.Sc.Test(t)
			var logs bytes.Buffer
			sw.Svc.Logger = zerolog.New(zerolog.SyncWriter(&logs))
			i := &hub.TrackerSourceInput{
				Repository: &hub.Repository{
					URL: tc.repositoryURL,
				},
				RepositoryMetadata: &hub.RepositoryMetadata{
					Ignore: tc.ignore,
				},
				PackagesRegistered: tc.packagesRegistered,
				Svc:                sw.Svc,
			}
			il := &repo.HelmIndexLoaderMock{}
			il.Test(t)
			tg := &oci.TagsGetterMock{}
			tg.Test(t)
			if tc.tags != nil {
				tg.On("Tags", i.Svc.Ctx, i.Repository, true).Return(tc.tags, nil)
			} else {
				il.On("LoadIndex", i.Repository).Return(&helmrepo.IndexFile{
					Entries: map[string]helmrepo.ChartVersions{
						"pkg1": tc.chartVersions,
					},
				}, "", nil)
			}

			// Run test and check expectations
			expectedPackages := make(map[string]*hub.Package)
			for _, p := range tc.expectedPackages {
				p.Repository = i.Repository
				expectedPackages[pkg.BuildKey(p)] = p
			}
			packages, err := NewTrackerSource(i, withIndexLoader(il), withOCITagsGetter(tg)).GetPackagesAvailable()
			assert.Equal(t, expectedPackages, packages)
			assert.NoError(t, err)
			assert.NotContains(t, logs.String(), "recover")
			il.AssertExpectations(t)
			tg.AssertExpectations(t)
			sw.AssertExpectations(t)
		})
	}
}

func TestExtractContainersImages(t *testing.T) {
	const podManifest = `
apiVersion: v1
kind: Pod
metadata:
  name: pkg1
spec:
  containers:
    - name: pkg1
      image: registry.io/repo/pkg1:1.0.0
`

	t.Run("valid chart", func(t *testing.T) {
		t.Parallel()

		// Read test chart
		f, err := os.Open("testdata/artifact-hub-0.19.0.tgz")
		require.NoError(t, err)
		chrt, err := loader.LoadArchive(f)
		require.NoError(t, err)

		// Extract containers images and check expectations
		containersImages, err := extractContainersImages(chrt)
		require.NoError(t, err)
		assert.Equal(t, []string{
			"postgres:12",
			"bitnami/kubectl:1.29",
			"artifacthub/hub:v0.19.0",
			"aquasec/trivy:0.16.0",
			"docker.io/bitnami/minideb:stretch",
			"docker.io/postgres:12",
			"artifacthub/db-migrator:v0.19.0",
			"artifacthub/scanner:v0.19.0",
			"artifacthub/tracker:v0.19.0",
		}, containersImages)
	})

	t.Run("values schema references are not fetched", func(t *testing.T) {
		t.Parallel()

		// Setup server the values schema refers to
		var requests atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			_, _ = w.Write([]byte(`{"type": "object"}`))
		}))
		t.Cleanup(ts.Close)

		// Prepare chart with a values schema that refers to the server
		chrt := &chart.Chart{
			Metadata: &chart.Metadata{
				APIVersion: chart.APIVersionV2,
				Name:       "pkg1",
				Version:    "1.0.0",
			},
			Schema: []byte(`{"$ref": "` + ts.URL + `/schema.json"}`),
			Templates: []*chart.File{
				{
					Name: "templates/pod.yaml",
					Data: []byte(podManifest),
				},
			},
			Values: map[string]interface{}{},
		}

		// Extract containers images and check expectations
		containersImages, err := extractContainersImages(chrt)
		require.NoError(t, err)
		assert.Equal(t, []string{"registry.io/repo/pkg1:1.0.0"}, containersImages)
		assert.Zero(t, requests.Load())
	})

	t.Run("panic running helm dry-run install", func(t *testing.T) {
		t.Parallel()

		chrt := &chart.Chart{
			Values: map[string]interface{}{},
		}

		containersImages, err := extractContainersImages(chrt)
		assert.Nil(t, containersImages)
		assert.Error(t, err)
		assert.True(t, strings.HasPrefix(err.Error(), "panic running helm dry-run install"))
	})
}

func TestEnrichPackageFromAnnotations(t *testing.T) {
	testCases := []struct {
		pkg            *hub.Package
		annotations    map[string]string
		expectedPkg    *hub.Package
		expectedErrMsg string
	}{
		// Changes
		{
			&hub.Package{},
			map[string]string{
				changesAnnotation: `
- Added cool feature
- Fixed minor bug
`,
			},
			&hub.Package{
				Changes: []*hub.Change{
					{
						Description: "Added cool feature",
					},
					{
						Description: "Fixed minor bug",
					},
				},
			},
			"",
		},
		{
			&hub.Package{},
			map[string]string{
				changesAnnotation: `
- kind: added
  description: Cool feature
- kind: fixed
  description: Minor bug
`,
			},
			&hub.Package{
				Changes: []*hub.Change{
					{
						Kind:        "added",
						Description: "Cool feature",
					},
					{
						Kind:        "fixed",
						Description: "Minor bug",
					},
				},
			},
			"",
		},
		// CRDs
		{
			&hub.Package{},
			map[string]string{
				crdsAnnotation: `
- kind: MyKind
  version: v1
  name: mykind
  displayName: My Kind
  description: Some nice description
`,
			},
			&hub.Package{
				CRDs: []interface{}{
					map[string]interface{}{
						"description": "Some nice description",
						"displayName": "My Kind",
						"kind":        "MyKind",
						"name":        "mykind",
						"version":     "v1",
					},
				},
			},
			"",
		},
		// CRDs examples
		{
			&hub.Package{},
			map[string]string{
				crdsExamplesAnnotation: `
- apiVersion: v1
  kind: MyKind
  metadata:
    name: mykind
  spec:
    replicas: 1
`,
			},
			&hub.Package{
				CRDsExamples: []interface{}{
					map[string]interface{}{
						"apiVersion": "v1",
						"kind":       "MyKind",
						"metadata": map[string]interface{}{
							"name": "mykind",
						},
						"spec": map[string]interface{}{
							"replicas": 1,
						},
					},
				},
			},
			"",
		},
		// Images
		{
			&hub.Package{},
			map[string]string{
				imagesAnnotation: `
- name: img1
  image: repo/img1:1.0.0
- name: img2
  image: repo/img2:2.0.0
  whitelisted: true
`,
			},
			&hub.Package{
				ContainersImages: []*hub.ContainerImage{
					{
						Name:  "img1",
						Image: "repo/img1:1.0.0",
					},
					{
						Name:        "img2",
						Image:       "repo/img2:2.0.0",
						Whitelisted: true,
					},
				},
			},
			"",
		},
		{
			&hub.Package{},
			map[string]string{
				imagesAnnotation: `
- name: img1
  image: ":"
`,
			},
			&hub.Package{},
			"invalid image reference: could not parse reference",
		},
		{
			&hub.Package{},
			map[string]string{
				helmImagesAnnotation: `
- name: img1
  image: repo/img1:1.0.0
- name: img2
  image: repo/img2:2.0.0
`,
			},
			&hub.Package{
				ContainersImages: []*hub.ContainerImage{
					{
						Name:  "img1",
						Image: "repo/img1:1.0.0",
					},
					{
						Name:  "img2",
						Image: "repo/img2:2.0.0",
					},
				},
			},
			"",
		},
		{
			&hub.Package{},
			map[string]string{
				helmImagesAnnotation: `
- name: img1
  image: repo/img1:1.0.0
- name: img2
  image: repo/img2:2.0.0
`,
				imagesAnnotation: `
- name: img2
  image: repo/img2:2.0.0
  whitelisted: true
- name: img3
  image: repo/img3:3.0.0
  platforms:
    - linux/amd64
`,
			},
			&hub.Package{
				ContainersImages: []*hub.ContainerImage{
					{
						Name:  "img1",
						Image: "repo/img1:1.0.0",
					},
					{
						Name:        "img2",
						Image:       "repo/img2:2.0.0",
						Whitelisted: true,
					},
					{
						Name:      "img3",
						Image:     "repo/img3:3.0.0",
						Platforms: []string{"linux/amd64"},
					},
				},
			},
			"",
		},
		{
			&hub.Package{},
			map[string]string{
				helmImagesAnnotation: `
- name: img1
  image: ":"
`,
			},
			&hub.Package{},
			"invalid image reference: could not parse reference",
		},
		{
			&hub.Package{},
			map[string]string{
				helmImagesAnnotation: "-",
			},
			&hub.Package{},
			"invalid annotation: invalid helm images value",
		},
		// License
		{
			&hub.Package{},
			map[string]string{
				licenseAnnotation: "Apache-2.0",
			},
			&hub.Package{
				License: "Apache-2.0",
			},
			"",
		},
		{
			&hub.Package{
				License: "GPL-3",
			},
			map[string]string{
				licenseAnnotation: "Apache-2.0",
			},
			&hub.Package{
				License: "Apache-2.0",
			},
			"",
		},
		{
			&hub.Package{
				License: "Apache-2.0",
			},
			map[string]string{
				licenseAnnotation: "",
			},
			&hub.Package{
				License: "Apache-2.0",
			},
			"",
		},
		// Links
		{
			&hub.Package{},
			map[string]string{
				linksAnnotation: `"{\"`,
			},
			&hub.Package{},
			"invalid links value",
		},
		{
			&hub.Package{
				Links: []*hub.Link{
					{
						Name: "",
						URL:  "https://link1.url",
					},
				},
			},
			map[string]string{
				linksAnnotation: "[null]",
			},
			&hub.Package{
				Links: []*hub.Link{
					{
						Name: "",
						URL:  "https://link1.url",
					},
				},
			},
			"invalid links value",
		},
		{
			&hub.Package{
				Links: []*hub.Link{
					{
						Name: "",
						URL:  "https://link1.url",
					},
				},
			},
			map[string]string{
				linksAnnotation: `"{\"`,
			},
			&hub.Package{
				Links: []*hub.Link{
					{
						Name: "",
						URL:  "https://link1.url",
					},
				},
			},
			"invalid links value",
		},
		{
			&hub.Package{},
			map[string]string{
				linksAnnotation: `
- name: link1
  url: https://link1.url
`,
			},
			&hub.Package{
				Links: []*hub.Link{
					{
						Name: "link1",
						URL:  "https://link1.url",
					},
				},
			},
			"",
		},
		{
			&hub.Package{
				Links: []*hub.Link{
					{
						Name: "",
						URL:  "https://link1.url",
					},
				},
			},
			map[string]string{
				linksAnnotation: `
- name: link1
  url: https://link1.url
- name: link2
  url: https://link2.url
`,
			},
			&hub.Package{
				Links: []*hub.Link{
					{
						Name: "link1",
						URL:  "https://link1.url",
					},
					{
						Name: "link2",
						URL:  "https://link2.url",
					},
				},
			},
			"",
		},
		// Maintainers
		{
			&hub.Package{},
			map[string]string{
				maintainersAnnotation: `"{\"`,
			},
			&hub.Package{},
			"invalid maintainers value",
		},
		{
			&hub.Package{
				Maintainers: []*hub.Maintainer{
					{
						Name:  "user1",
						Email: "user1@email.com",
					},
				},
			},
			map[string]string{
				maintainersAnnotation: "[null]",
			},
			&hub.Package{
				Maintainers: []*hub.Maintainer{
					{
						Name:  "user1",
						Email: "user1@email.com",
					},
				},
			},
			"invalid maintainers value",
		},
		{
			&hub.Package{
				Maintainers: []*hub.Maintainer{
					{
						Name:  "user1",
						Email: "user1@email.com",
					},
				},
			},
			map[string]string{
				maintainersAnnotation: `"{\"`,
			},
			&hub.Package{
				Maintainers: []*hub.Maintainer{
					{
						Name:  "user1",
						Email: "user1@email.com",
					},
				},
			},
			"invalid maintainers value",
		},
		{
			&hub.Package{},
			map[string]string{
				maintainersAnnotation: `
- name: user1
  email: user1@email.com
`,
			},
			&hub.Package{
				Maintainers: []*hub.Maintainer{
					{
						Name:  "user1",
						Email: "user1@email.com",
					},
				},
			},
			"",
		},
		{
			&hub.Package{
				Maintainers: []*hub.Maintainer{
					{
						Name:  "user1",
						Email: "user1@email.com",
					},
				},
			},
			map[string]string{
				maintainersAnnotation: `
- name: user1-updated
  email: user1@email.com
- name: user2
  email: user2@email.com
`,
			},
			&hub.Package{
				Maintainers: []*hub.Maintainer{
					{
						Name:  "user1-updated",
						Email: "user1@email.com",
					},
					{
						Name:  "user2",
						Email: "user2@email.com",
					},
				},
			},
			"",
		},
		// Operator flag
		{
			&hub.Package{},
			map[string]string{
				operatorAnnotation: "invalid",
			},
			&hub.Package{},
			"invalid operator value",
		},
		{
			&hub.Package{},
			map[string]string{
				operatorAnnotation: "true",
			},
			&hub.Package{
				IsOperator: true,
			},
			"",
		},
		{
			&hub.Package{
				IsOperator: true,
			},
			map[string]string{
				operatorAnnotation: "false",
			},
			&hub.Package{
				IsOperator: false,
			},
			"",
		},
		{
			&hub.Package{
				IsOperator: true,
			},
			map[string]string{},
			&hub.Package{
				IsOperator: true,
			},
			"",
		},
		// Operator capabilities
		{
			&hub.Package{},
			map[string]string{
				operatorCapabilitiesAnnotation: "invalid",
			},
			&hub.Package{
				Capabilities: "",
			},
			"invalid operator capabilities value",
		},
		{
			&hub.Package{},
			map[string]string{
				operatorCapabilitiesAnnotation: "Basic Install",
			},
			&hub.Package{
				Capabilities: "basic install",
			},
			"",
		},
		// Prerelease
		{
			&hub.Package{},
			map[string]string{
				prereleaseAnnotation: "invalid",
			},
			&hub.Package{},
			"invalid prerelease value",
		},
		{
			&hub.Package{},
			map[string]string{
				prereleaseAnnotation: "true",
			},
			&hub.Package{
				Prerelease: true,
			},
			"",
		},
		{
			&hub.Package{
				Prerelease: true,
			},
			map[string]string{
				prereleaseAnnotation: "false",
			},
			&hub.Package{
				Prerelease: false,
			},
			"",
		},
		{
			&hub.Package{
				Prerelease: true,
			},
			map[string]string{},
			&hub.Package{
				Prerelease: true,
			},
			"",
		},
		// Recommendations
		{
			&hub.Package{},
			map[string]string{
				recommendationsAnnotation: "[null]",
			},
			&hub.Package{},
			"invalid recommendations value",
		},
		{
			&hub.Package{},
			map[string]string{
				recommendationsAnnotation: `
- url: https://artifacthub.io/packages/helm/artifact-hub/artifact-hub
`,
			},
			&hub.Package{
				Recommendations: []*hub.Recommendation{
					{
						URL: "https://artifacthub.io/packages/helm/artifact-hub/artifact-hub",
					},
				},
			},
			"",
		},
		// Screenshots
		{
			&hub.Package{},
			map[string]string{
				screenshotsAnnotation: "[null]",
			},
			&hub.Package{},
			"invalid screenshots value",
		},
		{
			&hub.Package{},
			map[string]string{
				screenshotsAnnotation: `
- title: Screenshot 1
  url: https://artifacthub.io/screenshot1.jpg
`,
			},
			&hub.Package{
				Screenshots: []*hub.Screenshot{
					{
						Title: "Screenshot 1",
						URL:   "https://artifacthub.io/screenshot1.jpg",
					},
				},
			},
			"",
		},
		// Security updates
		{
			&hub.Package{},
			map[string]string{
				securityUpdatesAnnotation: "true",
			},
			&hub.Package{
				ContainsSecurityUpdates: true,
			},
			"",
		},
		// Sign key
		{
			&hub.Package{},
			map[string]string{
				signKeyAnnotation: "",
			},
			&hub.Package{},
			"sign key url not provided",
		},
		{
			&hub.Package{},
			map[string]string{
				signKeyAnnotation: "null",
			},
			&hub.Package{},
			"sign key url not provided",
		},
		{
			&hub.Package{},
			map[string]string{
				signKeyAnnotation: `
fingerprint: 0011223344
`,
			},
			&hub.Package{},
			"sign key url not provided",
		},
		{
			&hub.Package{},
			map[string]string{
				signKeyAnnotation: `
fingerprint: 0011223344
url: https://key.url
`,
			},
			&hub.Package{
				SignKey: &hub.SignKey{
					Fingerprint: "0011223344",
					URL:         "https://key.url",
				},
			},
			"",
		},
		// Multiple errors
		{
			&hub.Package{},
			map[string]string{
				crdsAnnotation:         "[null]",
				crdsExamplesAnnotation: "[null]",
			},
			&hub.Package{},
			"2 errors occurred:\n\t* invalid annotation: invalid crds value\n\t* invalid annotation: invalid crdsExamples value\n\n",
		},
		{
			&hub.Package{},
			map[string]string{
				signKeyAnnotation: `
fingerprint: 0011223344
`,
				prereleaseAnnotation: "invalid",
			},
			&hub.Package{},
			"2 errors occurred:\n\t* invalid annotation: invalid prerelease value\n\t* invalid annotation: sign key url not provided\n\n",
		},
	}
	for i, tc := range testCases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			err := EnrichPackageFromAnnotations(tc.pkg, tc.annotations)
			if tc.expectedErrMsg != "" {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tc.expectedErrMsg)
			} else {
				assert.Nil(t, err)
			}
			assert.Equal(t, tc.expectedPkg, tc.pkg)
		})
	}
}

func TestEnrichPackageFromChartNilEntries(t *testing.T) {
	t.Parallel()

	p := &hub.Package{}
	chrt := &chart.Chart{
		Metadata: &chart.Metadata{
			Name:         "pkg1",
			Dependencies: []*chart.Dependency{nil, {Name: "dep1", Version: "1.0.0"}},
			Maintainers:  []*chart.Maintainer{nil, {Name: "user1", Email: "user1@email.com"}},
		},
	}
	EnrichPackageFromChart(p, chrt)
	assert.Len(t, p.Data[dependenciesKey], 1)
	assert.Equal(t, []*hub.Maintainer{{Name: "user1", Email: "user1@email.com"}}, p.Maintainers)
}

func TestGetChartsNilEntries(t *testing.T) {
	t.Parallel()

	sw := source.NewTestsServicesWrapper()
	il := &repo.HelmIndexLoaderMock{}
	r := &hub.Repository{URL: "https://example.com"}
	valid := &helmrepo.ChartVersion{Metadata: &chart.Metadata{Name: "pkg1", Version: "1.0.0"}}
	il.On("LoadIndex", r).Return(&helmrepo.IndexFile{
		Entries: map[string]helmrepo.ChartVersions{
			"pkg1": {nil, &helmrepo.ChartVersion{Metadata: nil}, valid},
		},
	}, "digest", nil)

	s := NewTrackerSource(&hub.TrackerSourceInput{Repository: r, Svc: sw.Svc}, withIndexLoader(il))
	charts, err := s.getCharts()
	require.NoError(t, err)
	assert.Equal(t, map[string][]*helmrepo.ChartVersion{"pkg1": {valid}}, charts)
	il.AssertExpectations(t)
}

func withIndexLoader(il hub.HelmIndexLoader) func(s *TrackerSource) {
	return func(s *TrackerSource) {
		s.il = il
	}
}

func withOCITagsGetter(tg hub.OCITagsGetter) func(s *TrackerSource) {
	return func(s *TrackerSource) {
		s.tg = tg
	}
}
