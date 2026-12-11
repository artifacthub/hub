package krew

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/pkg"
	"github.com/artifacthub/hub/internal/tests"
	"github.com/artifacthub/hub/internal/tracker/source"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/krew/pkg/index"
)

func TestTrackerSource(t *testing.T) {
	t.Run("no packages in path", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path1",
			Svc:        sw.Svc,
		}

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("invalid package metadata file", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path2",
			Svc:        sw.Svc,
		}
		expectedErr := "error getting package manifest (path: testdata/path2/plugins/manifest.yaml): error unmarshaling plugin manifest file: error converting YAML to JSON: yaml: line 3: found unexpected end of stream"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("invalid version in package metadata file", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path3",
			Svc:        sw.Svc,
		}
		expectedErr := "error getting package manifest (path: testdata/path3/plugins/manifest.yaml): error validating plugin manifest: 1 error occurred:\n\t* invalid version (semver expected): invalid semantic version\n\n"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("one package returned, no errors", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path4",
			Svc:        sw.Svc,
		}

		// Run test and check expectations
		manifestRaw, _ := os.ReadFile("testdata/path4/plugins/manifest.yaml")
		p := &hub.Package{
			Name:        "test-plugin",
			DisplayName: "My test plugin",
			Description: "Test plugin",
			Category:    hub.PackageCategory(6),
			HomeURL:     "https://test/plugin",
			Keywords:    []string{"kubernetes", "kubectl", "plugin", "networking", "security"},
			Readme:      "This is just a test plugin",
			Version:     "0.1.0",
			Provider:    "Some organization",
			Repository:  i.Repository,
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
			Maintainers: []*hub.Maintainer{
				{
					Name:  "user1",
					Email: "user1@email.com",
				},
				{
					Name:  "user2",
					Email: "user2@email.com",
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
			Data: map[string]interface{}{
				RawManifestKey: string(manifestRaw),
				PlatformsKey:   []string{"linux/amd64"},
			},
		}
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})
}

func TestTrackerSourceIgnoredPackages(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		desc             string
		ignoredVersion   string
		expectedReturned bool
	}{
		{
			"ignored package not returned",
			`^0\.1\.0$`,
			false,
		},
		{
			"package returned when ignore entry version does not match",
			`^0\.2\.0$`,
			true,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			// Setup services and expectations
			sw := source.NewTestsServicesWrapper()
			r := &hub.Repository{}
			i := &hub.TrackerSourceInput{
				Repository: r,
				RepositoryMetadata: &hub.RepositoryMetadata{
					Ignore: []*hub.RepositoryIgnoreEntry{{Name: "test-plugin", Version: tc.ignoredVersion}},
				},
				Root:     tests.OpenRoot(t, "."),
				BasePath: "testdata/path4",
				Svc:      sw.Svc,
			}

			// Run test and check expectations (when returned, the package must
			// be the same as the one returned without an ignore list)
			expectedPackages := map[string]*hub.Package{}
			if tc.expectedReturned {
				var err error
				expectedPackages, err = NewTrackerSource(&hub.TrackerSourceInput{
					Repository: r,
					Root:       tests.OpenRoot(t, "."),
					BasePath:   "testdata/path4",
					Svc:        sw.Svc,
				}).GetPackagesAvailable()
				require.NoError(t, err)
				require.Len(t, expectedPackages, 1)
				require.Contains(t, expectedPackages, "test-plugin@0.1.0")
			}
			packages, err := NewTrackerSource(i).GetPackagesAvailable()
			assert.Equal(t, expectedPackages, packages)
			assert.NoError(t, err)
			sw.AssertExpectations(t)
		})
	}
}

func TestTrackerSourceFilesOutsideRepository(t *testing.T) {
	t.Parallel()

	// Setup some repositories that use links to get to a valid plugin manifest
	// file, located in one of them (repo1)
	tmpDir := t.TempDir()
	require.NoError(t, os.CopyFS(filepath.Join(tmpDir, "repo1"), os.DirFS("testdata/path4")))
	for _, repo := range []string{"repo2", "repo3", "repo4"} {
		require.NoError(t, os.Mkdir(filepath.Join(tmpDir, repo), 0o755))
	}
	require.NoError(t, os.Symlink("../repo1/plugins", filepath.Join(tmpDir, "repo2", "plugins")))
	require.NoError(t, os.Mkdir(filepath.Join(tmpDir, "repo3", "plugins"), 0o755))
	require.NoError(t, os.Symlink(
		"../../repo1/plugins/manifest.yaml",
		filepath.Join(tmpDir, "repo3", "plugins", "manifest.yaml"),
	))
	require.NoError(t, os.CopyFS(filepath.Join(tmpDir, "repo4", "other"), os.DirFS("testdata/path4/plugins")))
	require.NoError(t, os.Symlink("other", filepath.Join(tmpDir, "repo4", "plugins")))

	testCases := []struct {
		desc             string
		repo             string
		expectedPackages int
		expectedErr      string
		expectedWarning  string
	}{
		{"regular plugins directory and manifest file", "repo1", 1, "", ""},
		{"plugins directory is a link to a directory outside the repository", "repo2", 0, "error reading plugins directory: ", ""},
		{"manifest is a link to a file outside the repository", "repo3", 0, "", "error getting package manifest (path: plugins/manifest.yaml): error reading plugin manifest file: "},
		{"plugins directory is a link to a directory inside the repository", "repo4", 1, "", ""},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			// Setup services and expectations
			sw := source.NewTestsServicesWrapper()
			i := &hub.TrackerSourceInput{
				Repository: &hub.Repository{},
				Root:       tests.OpenRoot(t, filepath.Join(tmpDir, tc.repo)),
				BasePath:   ".",
				Svc:        sw.Svc,
			}
			if tc.expectedWarning != "" {
				sw.Ec.On("Append", i.Repository.RepositoryID, mock.MatchedBy(func(err string) bool {
					return strings.HasPrefix(err, tc.expectedWarning)
				})).Return()
			}

			// Run test and check expectations
			packages, err := NewTrackerSource(i).GetPackagesAvailable()
			if tc.expectedErr != "" {
				assert.ErrorContains(t, err, tc.expectedErr)
			} else {
				assert.NoError(t, err)
			}
			assert.Len(t, packages, tc.expectedPackages)
			sw.AssertExpectations(t)
		})
	}
}

func TestEmptyAndNullInputs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		content string
	}{
		{"empty", ""},
		{"comment only", "# comment\n"},
		{"null", "null\n"},
	} {
		t.Run("manifest/"+tc.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "manifest.yaml"), []byte(tc.content), 0o600))
			manifest, manifestRaw, err := GetManifest(tests.OpenRoot(t, tmpDir), "manifest.yaml")
			assert.EqualError(t, err, "error unmarshaling plugin manifest file: empty content")
			assert.Nil(t, manifest)
			assert.Nil(t, manifestRaw)
		})
	}

	t.Run("platform with nil selector is ignored", func(t *testing.T) {
		t.Parallel()
		manifest := &index.Plugin{
			ObjectMeta: metav1.ObjectMeta{Name: "test-plugin"},
			Spec: index.PluginSpec{
				Version:          "v0.1.0",
				ShortDescription: "Test plugin",
				Platforms:        []index.Platform{{Selector: nil}},
			},
		}
		p, err := PreparePackage(&hub.Repository{}, manifest, nil)
		require.NoError(t, err)
		assert.Equal(t, "test-plugin", p.Name)
		assert.Empty(t, p.Data[PlatformsKey])
	})

	for _, tc := range []struct {
		name       string
		annotation string
		wantErr    string
	}{
		{"links", linksAnnotation, "invalid links value"},
		{"maintainers", maintainersAnnotation, "invalid maintainers value"},
		{"recommendations", recommendationsAnnotation, "invalid recommendations value"},
		{"screenshots", screenshotsAnnotation, "invalid screenshots value"},
	} {
		t.Run("null entry in "+tc.name, func(t *testing.T) {
			t.Parallel()
			err := enrichPackageFromAnnotations(&hub.Package{}, map[string]string{tc.annotation: "[null]"})
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}
