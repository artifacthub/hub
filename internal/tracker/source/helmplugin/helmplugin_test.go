package helmplugin

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/pkg"
	"github.com/artifacthub/hub/internal/tests"
	"github.com/artifacthub/hub/internal/tracker/source"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

	t.Run("empty or null metadata file", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name    string
			content string
		}{
			{"empty", ""},
			{"comment only", "# comment\n"},
			{"null", "null\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tmpDir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "plugin.yaml"), []byte(tc.content), 0o600))
				md, err := GetMetadata(tests.OpenRoot(t, tmpDir), "plugin.yaml")
				assert.EqualError(t, err, "error unmarshaling plugin metadata file: empty content")
				assert.Nil(t, md)
			})
		}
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
		expectedErr := "error getting plugin metadata (path: testdata/path2/plugin.yaml): error unmarshaling plugin metadata file: error converting YAML to JSON: yaml: line 3: found unexpected end of stream"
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
		expectedErr := "error getting plugin metadata (path: testdata/path3/plugin.yaml): error validating plugin metadata: 1 error occurred:\n\t* invalid version (semver expected): invalid semantic version\n\n"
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
		p := &hub.Package{
			Name:        "test-plugin",
			Keywords:    []string{"helm", "helm-plugin"},
			Description: "This is a sample test plugin",
			Version:     "0.1.0",
			Readme:      "This is the readme file of the plugin\n",
			Repository:  i.Repository,
			License:     "Apache-2.0",
			Links: []*hub.Link{
				{
					Name: "Source",
					URL:  i.Repository.URL,
				},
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

func TestGetMetadataFileOutsideRepository(t *testing.T) {
	t.Parallel()

	// Setup a repository whose plugin metadata file is a link to a valid one
	// located outside of it
	tmpDir := t.TempDir()
	require.NoError(t, os.CopyFS(filepath.Join(tmpDir, "outside"), os.DirFS("testdata/path4")))
	require.NoError(t, os.Mkdir(filepath.Join(tmpDir, "repo"), 0o755))
	require.NoError(t, os.Symlink("../outside/plugin.yaml", filepath.Join(tmpDir, "repo", "plugin.yaml")))

	// The metadata file can only be read from the root it is located in
	md, err := GetMetadata(tests.OpenRoot(t, filepath.Join(tmpDir, "outside")), "plugin.yaml")
	assert.NoError(t, err)
	assert.NotNil(t, md)
	md, err = GetMetadata(tests.OpenRoot(t, filepath.Join(tmpDir, "repo")), "plugin.yaml")
	assert.Error(t, err)
	assert.Nil(t, md)
}
