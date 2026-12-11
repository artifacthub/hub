package olm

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
	basePkg := &hub.Package{
		Name:         "test-operator",
		DisplayName:  "Test Operator",
		Description:  "This is just a test",
		Keywords:     []string{"Test", "Application Runtime"},
		Readme:       "Test Operator README",
		Version:      "0.1.0",
		IsOperator:   true,
		Capabilities: "Basic Install",
		ContainersImages: []*hub.ContainerImage{
			{
				Image: "repo.url:latest",
			},
			{
				Name:  "image1",
				Image: "registry.io/image1:1.0.0",
			},
			{
				Name:        "image2",
				Image:       "registry.io/image2:1.0.0",
				Whitelisted: true,
			},
		},
		Provider: "Test",
		TS:       1561735380,
		Channels: []*hub.Channel{
			{
				Name:    "alpha",
				Version: "0.1.0",
			},
		},
		DefaultChannel: "alpha",
		License:        "Apache-2.0",
		Links: []*hub.Link{
			{
				Name: "Sample link",
				URL:  "https://sample.link",
			},
			{
				Name: "source",
				URL:  "https://github.com/test/test-operator",
			},
		},
		Changes: []*hub.Change{
			{
				Description: "feature 1",
			},
			{
				Description: "fix 1",
			},
		},
		ContainsSecurityUpdates: true,
		Prerelease:              true,
		Install:                 "Install instructions (markdown)\n",
		Maintainers: []*hub.Maintainer{
			{
				Name:  "Test",
				Email: "test@email.com",
			},
		},
		CRDs: []interface{}{
			map[string]interface{}{
				"description": "Test CRD",
				"displayName": "Test",
				"kind":        "Test",
				"name":        "test.crds.com",
				"version":     "v1",
			},
		},
		CRDsExamples: []interface{}{
			map[string]interface{}{
				"apiVersion": "crds.com/v1",
				"kind":       "Test",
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
			formatKey:           "packageManifest",
			isGlobalOperatorKey: true,
		},
	}
	imageData, _ := os.ReadFile("testdata/red-dot.png")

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

	t.Run("invalid csv file name", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path2",
			Svc:        sw.Svc,
		}
		expectedErr := "error getting package metadata: error getting package test-operator csv (path: testdata/path2/test-operator/0.1.0): csv file not found"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("invalid changes annotation", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path3",
			Svc:        sw.Svc,
		}
		expectedErr := "error preparing package test-operator version 0.1.0: invalid changes annotation. Please use quotes on strings that include any of the following characters: {}:[],&*#?|-<>=!%@"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("error saving logo image, package returned anyway", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path4",
			Svc:        sw.Svc,
		}
		sw.Is.On("SaveImage", sw.Svc.Ctx, imageData).Return("", tests.ErrFake)
		expectedErr := "error preparing package test-operator version 0.1.0 logo image: error saving image: fake error for tests"
		sw.Ec.On("Append", i.Repository.RepositoryID, expectedErr).Return()

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		p.Digest = "8593896476590401712"
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("one package returned (package manifest format), no errors", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path4",
			Svc:        sw.Svc,
		}
		sw.Is.On("SaveImage", sw.Svc.Ctx, imageData).Return("logoImageID", nil)

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		p.LogoImageID = "logoImageID"
		p.Digest = "8593896476590401712"
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("two packages returned (bundle format), no errors", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			Root:       tests.OpenRoot(t, "."),
			BasePath:   "testdata/path5",
			Svc:        sw.Svc,
		}
		sw.Is.On("SaveImage", sw.Svc.Ctx, imageData).Return("logoImageID", nil)

		// Run test and check expectations
		p1 := source.ClonePackage(basePkg)
		p1.Repository = i.Repository
		p1.Category = hub.PackageCategory(6)
		p1.LogoImageID = "logoImageID"
		p1.Channels = []*hub.Channel{
			{
				Name:    "alpha",
				Version: "0.2.0",
			},
			{
				Name:    "stable",
				Version: "0.1.0",
			},
		}
		p1.DefaultChannel = "stable"
		p1.Data = map[string]interface{}{
			formatKey:           "bundle",
			isGlobalOperatorKey: true,
		}
		p1.Digest = "10644756248648523549"
		p2 := source.ClonePackage(p1)
		p2.Version = "0.2.0"
		p2.Category = hub.UnknownCategory
		p2.Digest = "6605061498162416521"
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p1): p1,
			pkg.BuildKey(p2): p2,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("ignored package not returned, logo not processed (package manifest format)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			RepositoryMetadata: &hub.RepositoryMetadata{
				Ignore: []*hub.RepositoryIgnoreEntry{{Name: "test-operator", Version: `^0\.1\.0$`}},
			},
			Root:     tests.OpenRoot(t, "."),
			BasePath: "testdata/path4",
			Svc:      sw.Svc,
		}

		// Run test and check expectations
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("package returned when ignore entry version does not match (package manifest format)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			RepositoryMetadata: &hub.RepositoryMetadata{
				Ignore: []*hub.RepositoryIgnoreEntry{{Name: "test-operator", Version: `^0\.2\.0$`}},
			},
			Root:     tests.OpenRoot(t, "."),
			BasePath: "testdata/path4",
			Svc:      sw.Svc,
		}
		sw.Is.On("SaveImage", sw.Svc.Ctx, imageData).Return("logoImageID", nil)

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		p.LogoImageID = "logoImageID"
		p.Digest = "8593896476590401712"
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})

	t.Run("ignored version not used to set channels (bundle format)", func(t *testing.T) {
		t.Parallel()

		// Setup services and expectations
		sw := source.NewTestsServicesWrapper()
		i := &hub.TrackerSourceInput{
			Repository: &hub.Repository{},
			RepositoryMetadata: &hub.RepositoryMetadata{
				Ignore: []*hub.RepositoryIgnoreEntry{{Name: "test-operator", Version: `^0\.2\.0$`}},
			},
			Root:     tests.OpenRoot(t, "."),
			BasePath: "testdata/path5",
			Svc:      sw.Svc,
		}
		sw.Is.On("SaveImage", sw.Svc.Ctx, imageData).Return("logoImageID", nil).Once()

		// Run test and check expectations
		p := source.ClonePackage(basePkg)
		p.Repository = i.Repository
		p.Category = hub.PackageCategory(6)
		p.LogoImageID = "logoImageID"
		p.Channels = []*hub.Channel{
			{
				Name:    "alpha",
				Version: "0.1.0",
			},
			{
				Name:    "stable",
				Version: "0.1.0",
			},
		}
		p.DefaultChannel = "stable"
		p.Data = map[string]interface{}{
			formatKey:           "bundle",
			isGlobalOperatorKey: true,
		}
		p.Digest = "17802529201523149988"
		packages, err := NewTrackerSource(i).GetPackagesAvailable()
		assert.Equal(t, map[string]*hub.Package{
			pkg.BuildKey(p): p,
		}, packages)
		assert.NoError(t, err)
		sw.AssertExpectations(t)
	})
}

func TestGetMetadataFilesOutsideRepository(t *testing.T) {
	t.Parallel()

	// Setup a valid operator repository (repo1), plus another one that tries
	// to use a file located in it (repo2)
	tmpDir := t.TempDir()
	require.NoError(t, os.CopyFS(filepath.Join(tmpDir, "repo1"), os.DirFS("testdata/path4/test-operator")))
	require.NoError(t, os.CopyFS(filepath.Join(tmpDir, "repo2"), os.DirFS("testdata/path4/test-operator")))
	csvFile := "test-operator.v0.1.0.clusterserviceversion.yaml"
	require.NoError(t, os.Remove(filepath.Join(tmpDir, "repo2", "0.1.0", csvFile)))
	require.NoError(t, os.Symlink(
		filepath.Join("..", "..", "repo1", "0.1.0", csvFile),
		filepath.Join(tmpDir, "repo2", "0.1.0", csvFile),
	))

	t.Run("package version found in repository", func(t *testing.T) {
		t.Parallel()
		md, err := GetMetadata(tests.OpenRoot(t, filepath.Join(tmpDir, "repo1")), "0.1.0")
		require.NoError(t, err)
		require.NotNil(t, md)
		assert.Equal(t, "test-operator", md.Name)
	})

	t.Run("package manifest located in the parent of the repository is not used", func(t *testing.T) {
		t.Parallel()
		md, err := GetMetadata(tests.OpenRoot(t, filepath.Join(tmpDir, "repo1", "0.1.0")), ".")
		assert.NoError(t, err)
		assert.Nil(t, md)
	})

	t.Run("csv file is a link to a file outside the repository", func(t *testing.T) {
		t.Parallel()
		md, err := GetMetadata(tests.OpenRoot(t, filepath.Join(tmpDir, "repo2")), "0.1.0")
		assert.ErrorContains(t, err, "error reading csv file")
		assert.Nil(t, md)
	})
}

func TestEmptyAndNullInputs(t *testing.T) {
	t.Parallel()

	emptyContents := []struct {
		name    string
		content string
	}{
		{"empty", ""},
		{"comment only", "# comment\n"},
		{"null", "null\n"},
	}

	for _, tc := range emptyContents {
		t.Run("manifest/"+tc.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			require.NoError(t, os.CopyFS(tmpDir, os.DirFS("testdata/path5/test-operator")))
			require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "test-operator.package.yaml"), []byte(tc.content), 0o600))

			md, err := GetMetadata(tests.OpenRoot(t, tmpDir), "0.1.0")
			require.NoError(t, err)
			require.NotNil(t, md)
			assert.Equal(t, bundle, md.Format)
			assert.Equal(t, "test-operator", md.Name)
		})

		t.Run("csv/"+tc.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			require.NoError(t, os.CopyFS(tmpDir, os.DirFS("testdata/path4/test-operator")))
			csvPath := filepath.Join(tmpDir, "0.1.0", "test-operator.v0.1.0.clusterserviceversion.yaml")
			require.NoError(t, os.WriteFile(csvPath, []byte(tc.content), 0o600))

			md, err := GetMetadata(tests.OpenRoot(t, tmpDir), "0.1.0")
			assert.ErrorContains(t, err, "error unmarshaling csv file: empty content")
			assert.Nil(t, md)
		})

		t.Run("bundle annotations/"+tc.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			require.NoError(t, os.CopyFS(tmpDir, os.DirFS("testdata/path5/test-operator/0.1.0")))
			annPath := filepath.Join(tmpDir, "metadata", "annotations.yaml")
			require.NoError(t, os.WriteFile(annPath, []byte(tc.content), 0o600))

			md, err := GetMetadata(tests.OpenRoot(t, tmpDir), ".")
			assert.ErrorContains(t, err, "error unmarshaling annotations file: empty content")
			assert.Nil(t, md)
		})
	}

	t.Run("empty csv data and null relatedImages entry in getContainersImages", func(t *testing.T) {
		t.Parallel()
		md, err := GetMetadata(tests.OpenRoot(t, "testdata/path4/test-operator"), "0.1.0")
		require.NoError(t, err)

		images, err := getContainersImages(md.CSV, []byte(""))
		require.NoError(t, err)
		assert.Equal(t, []*hub.ContainerImage{{Image: "repo.url:latest"}}, images)

		images, err = getContainersImages(md.CSV, []byte("spec:\n  relatedImages:\n  - null\n  - image: registry.io/img:1.0.0\n"))
		require.NoError(t, err)
		assert.Equal(t, []*hub.ContainerImage{
			{Image: "repo.url:latest"},
			{Image: "registry.io/img:1.0.0"},
		}, images)
	})

	t.Run("null entries in alm-examples are filtered", func(t *testing.T) {
		t.Parallel()
		md, err := GetMetadata(tests.OpenRoot(t, "testdata/path4/test-operator"), "0.1.0")
		require.NoError(t, err)
		md.CSV.Annotations["alm-examples"] = `[null, {"apiVersion": "crds.com/v1", "kind": "Test"}]`

		p, err := PreparePackage(&hub.Repository{}, md)
		require.NoError(t, err)
		assert.Equal(t, []interface{}{
			map[string]interface{}{
				"apiVersion": "crds.com/v1",
				"kind":       "Test",
			},
		}, p.CRDsExamples)
	})

	for _, tc := range []struct {
		name       string
		annotation string
		wantErr    string
	}{
		{"recommendations", recommendationsAnnotation, "invalid recommendations value"},
		{"screenshots", screenshotsAnnotation, "invalid screenshots value"},
	} {
		t.Run("null entry in "+tc.name, func(t *testing.T) {
			t.Parallel()
			md, err := GetMetadata(tests.OpenRoot(t, "testdata/path4/test-operator"), "0.1.0")
			require.NoError(t, err)
			md.CSV.Annotations[tc.annotation] = "[null]"

			_, err = PreparePackage(&hub.Repository{}, md)
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}
